package cli

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BeMuCa/jaira/core/gate"
	"github.com/BeMuCa/jaira/core/gitref"
	coreidentity "github.com/BeMuCa/jaira/core/identity"
	"github.com/BeMuCa/jaira/core/lane"
	"github.com/BeMuCa/jaira/core/move"
	"github.com/BeMuCa/jaira/core/ticket"
	"github.com/BeMuCa/jaira/core/web"
)

// moveStand names the state of a ticket the page showed, so a move made on an
// older one is told from the rest.
func moveStand(t *ticket.Ticket, lanes *lane.Set) string {
	return standOf(t, lanes) + "/" + t.Assignee
}

// mayGo reports a lane the page offers: one the ticket walks into, and the
// ones it is put into by hand, to park it or to ask.
func mayGo(l *lane.Lane, t *ticket.Ticket) bool {
	return l.RequiresBlockedReason || l.RequiresQuestion || l.OnPath(t)
}

// moves is what the page offers for a ticket on the board. shown is what the
// page shows of it, which another worktree may have written.
func (w *webSource) moves(shown *ticket.Ticket) *web.Moves {
	t, err := w.s.Load(shown.ID)
	if err != nil {
		return &web.Moves{Why: "This ticket cannot be moved from here: " + err.Error()}
	}
	lanes, err := writableLanes(w.s, t)
	if err != nil {
		return &web.Moves{Why: "This ticket cannot be moved from here: " + err.Error()}
	}
	out := &web.Moves{Stand: moveStand(t, lanes)}
	cur, known := lanes.Get(t.Status)
	switch {
	case t.Status != shown.Status:
		out.Why = "Its newest state is in another worktree, so it cannot be moved from here."
	case known && personsLane(cur):
		out.Why = "A person decides in this lane: use Accept or Give back under Waiting."
	default:
		for _, l := range lanes.Lanes {
			if l.ID != t.Status && mayGo(l, t) {
				out.Lanes = append(out.Lanes, web.MoveLane{ID: l.ID, Name: l.Name})
			}
		}
	}
	return out
}

// MoveTicket makes the move 'jaira move <id> --to <lane>' makes for a person:
// the same gates, with no --force. Only a signed change of a registered device
// reaches it.
func (w *webSource) MoveTicket(in web.Move) (web.MovedTicket, error) {
	res, err := w.moveTicket(in)
	if err != nil {
		return web.MovedTicket{}, webRefusal(err)
	}
	t := res.Ticket
	out := web.MovedTicket{Lane: t.Status}
	if res.SettleErr != nil {
		out.Warning = "Moved, but trimming the lane failed: " + res.SettleErr.Error()
	}
	// Outside w.mu, as every push: a slow remote must not hold up the page.
	w.pushing.Lock()
	defer w.pushing.Unlock()
	switch {
	case w.refs.Usable() != nil:
		out.Local = true
	default:
		if err := sendFile(w.refs, t); errors.Is(err, gitref.ErrRaceLost) {
			// The remote has another state, so the move is not one.
			return web.MovedTicket{}, webRefusal(err)
		} else if err != nil {
			out.Sending = unsent(err)
		} else {
			out.Push = w.queued("")
		}
	}
	fireHook("move", w.s, t)
	return out, nil
}

func (w *webSource) moveTicket(in web.Move) (*move.Result, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.actAsNow()
	who := coreidentity.People(w.s.Root)
	t, err := w.s.Load(in.Ticket)
	if err != nil {
		return nil, err
	}
	stale := fmt.Errorf("%s changed since you opened it, nothing was moved: %w", ticket.Handle(t.ID), web.ErrConflict)
	if t.Rejected.Kind != "" {
		return nil, fmt.Errorf("%s is rejected: %w", ticket.Handle(t.ID), web.ErrConflict)
	}
	lanes, err := writableLanes(w.s, t)
	if err != nil {
		return nil, err
	}
	if moveStand(t, lanes) != in.Stand {
		return nil, stale
	}
	from := t.Status
	if cur, ok := lanes.Get(from); ok && personsLane(cur) {
		return nil, fmt.Errorf("a person decides in %s: use Accept or Give back: %w", cur.ID, web.ErrConflict)
	}
	if l, ok := lanes.Get(in.To); !ok || !mayGo(l, t) || in.To == from {
		return nil, fmt.Errorf("%s cannot go to %q: %w", ticket.Handle(t.ID), in.To, web.ErrInvalid)
	}

	envIn := func(tree string) (gate.Env, error) {
		all, err := w.s.List()
		var pe *ticket.PartialError
		if err != nil && !errors.As(err, &pe) {
			return gate.Env{}, err
		}
		return gateEnv(w.s, tree, lanes, all, who), nil
	}

	// A gate that asks git would look past the ticket's code in the checkout
	// this server runs on, and pass or refuse wrongly there: such a move needs a
	// worktree of the ticket's own. A board under no git has no code to miss.
	own := ticketsTree(worktrees(w.s.Root), ticket.Handle(t.ID))
	if own == "" && underGit(w.s.Root) {
		env, err := envIn(w.s.WorkTree())
		if err != nil {
			return nil, err
		}
		if asksGit(env, t, in.To) {
			h := ticket.Handle(t.ID)
			return nil, web.RefusedMove{Reasons: []web.Refusal{{Text: fmt.Sprintf(
				"This move is checked against the ticket's code, and the computer that runs jaira web has no worktree of its own for %s. Do it there in a terminal, where the code is: jaira move %s --to %s", h, h, in.To)}}}
		}
	}

	seen := in.Stand
	if len(in.Fill) > 0 {
		// Written before the gate is asked, and kept when it refuses for
		// something else, as 'jaira move' keeps --question and --what.
		t, err = w.s.Mutate(t.ID, func(t *ticket.Ticket) error {
			if moveStand(t, lanes) != in.Stand {
				return stale
			}
			return fill(w, lanes, t, in.Fill)
		})
		if err != nil {
			return nil, err
		}
		seen = moveStand(t, lanes)
	}

	// The gates ask git in the checkout the ticket's code is in, as 'jaira move'
	// run there does.
	env, err := envIn(cmp.Or(own, w.s.WorkTree()))
	if err != nil {
		return nil, err
	}
	res, err := move.Move(w.s, env, t.ID, move.Request{
		To:           in.To,
		Actor:        w.s.Actor,
		ActorAliases: coreidentity.Aliases(w.s.Root),
		ByPerson:     true,
		OwnNames:     coreidentity.Own(w.s.Root),
		ClaimOnPull:  true,
		Check: func(t *ticket.Ticket) error {
			if moveStand(t, lanes) != seen {
				return stale
			}
			return nil
		},
		Folder: fmt.Sprintf("%s-%s", coreidentity.Initials(w.s.Actor), time.Now().Format("20060102")),
		Prepare: func(tk *ticket.Ticket) error {
			_, err := w.s.StampCommits(tk, env.DeriveCommits, ticket.StillIn(tk.Status))
			return err
		},
	})
	if err != nil {
		return nil, err
	}
	if len(res.Refused) > 0 {
		t, err := w.s.Load(t.ID)
		if err != nil {
			return nil, err
		}
		return nil, web.RefusedMove{Reasons: plainRefusals(t, res.Refused)}
	}
	return res, nil
}

// asksGit reports a move the gate judges by what git says about the ticket's
// code. It asks move.LeavesShortPath and the gate themselves, with answers from
// git that only note the question, so it holds no rule of theirs a second time.
func asksGit(env gate.Env, t *ticket.Ticket, to string) bool {
	asked := false
	env.DeriveCommits = func(*ticket.Ticket) []string { asked = true; return nil }
	env.CommitsElsewhere = nil
	env.Hunt = func(*ticket.Ticket) gate.HuntReport { asked = true; return gate.HuntReport{} }
	env.Outgrown = func(*ticket.Ticket) (string, error) { asked = true; return "", nil }
	left, to, _ := move.LeavesShortPath(env, t, move.Request{To: to}) // its only error is Outgrown's
	if left != "" {
		full := *t
		full.ShortPath, full.ShortPathWhy = "", ""
		t = &full
	}
	gate.CheckAdvance(env, t, gate.Request{To: to, ByPerson: true})
	return asked
}

// underGit reports a directory in a git checkout. It looks for .git itself: a
// git that cannot be run must not read as a folder without git.
func underGit(dir string) bool {
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
		up := filepath.Dir(dir)
		if up == dir {
			return false
		}
		dir = up
	}
}

// fillable are the fields a refusal of the gate may be cured with from the
// page, beside what the board's lanes produce.
var fillable = []string{ticket.FieldGoal, ticket.FieldContext, ticket.FieldDoD, ticket.FieldQuestion, ticket.FieldBlockedReason,
	ticket.FieldOutcomeWhat, ticket.FieldOutcomeWhy, ticket.FieldOutcomeResolves, ticket.FieldRedTest}

// checklistOf are the fields that live in the body as a checklist.
var checklistOf = map[string]ticket.Section{ticket.FieldDoD: ticket.SectionDoD, "plan": ticket.SectionPlan}

// isTyped reports a field somebody can type; the diff and the commits come from git.
func isTyped(field string) bool {
	return field != "" && field != "diff" && field != ticket.FieldCommits
}

// fill writes what the page typed into fields that are still empty: it adds to
// a ticket, and replaces nothing somebody else wrote.
func fill(w *webSource, lanes *lane.Set, t *ticket.Ticket, values map[string]string) error {
	may := slices.Clone(fillable)
	for _, l := range lanes.Lanes {
		may = append(may, l.OutputProduces...)
	}
	var set []string
	for name, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if !slices.Contains(may, name) || !isTyped(name) {
			return fmt.Errorf("%s cannot be filled in here: %w", name, web.ErrInvalid)
		}
		if gate.Filled(t, name) {
			return fmt.Errorf("%s is not empty any more: %w", name, web.ErrConflict)
		}
		// These two are checklists in the body, not fields.
		if sec, ok := checklistOf[name]; ok {
			var lines []string
			for _, line := range strings.Split(v, "\n") {
				if strings.TrimSpace(line) != "" {
					lines = append(lines, line)
				}
			}
			if err := appendItems(t, sec, lines); err != nil {
				return err
			}
			continue
		}
		set = append(set, name+"="+v)
	}
	slices.Sort(set)
	var landed string
	if len(set) > 0 {
		if err := fieldChange(w.s, coreidentity.People(w.s.Root), set, false, &landed)(t); err != nil {
			return err
		}
	}
	now, err := ticket.Decode(t.Doc(), t.Path)
	if err != nil {
		return err
	}
	return ticket.SetReady(t.Doc(), gate.Ready(now))
}

// plainWords says what each refusal of the gate means to somebody on a phone,
// who can run no command.
var plainWords = map[string]string{
	gate.CodeMissingField:    "A field that every ticket in work needs is empty.",
	gate.CodeMissingOutcome:  "The account of what was done is not complete.",
	gate.CodeMissingProduces: "The lane it is in has not written its result yet.",
	gate.CodeShortPathJump:   "On the short path, a step in front has not written its result yet.",
	gate.CodeNeedsQuestion:   "That lane needs the question that holds the work up.",
	gate.CodeNeedsReason:     "That lane needs to know what the ticket is waiting for.",
	gate.CodeNeedsRedTest:    "A test that fails without the change has to be named.",
	gate.CodeBlocked:         "It waits for a ticket that is not finished.",
	gate.CodeSelfBlock:       "It is marked as waiting for itself.",
	gate.CodeWaitsOnPR:       "It waits for a pull request that is not merged.",
	gate.CodeNotOwner:        "It belongs to somebody else.",
	gate.CodeNeedsCommits:    "No commit carries this change yet. An agent has to commit it.",
	gate.CodeNeedsSignal:     "The definition of done is not met yet.",
	gate.CodePlanIncomplete:  "The plan is not finished.",
	gate.CodeNeedsHuman:      "A person has to accept it in the lane before, under Waiting.",
	gate.CodeNeedsApproval:   "That lane needs a person's approval first.",
	gate.CodeStepNotChosen:   "This ticket does not take that step.",
	gate.CodeNeedsReceipt:    "The lane it is in has not confirmed that it sent its result.",
	gate.CodeMaxRounds:       "It was sent back too often; somebody has to decide.",
	gate.CodeNeedsBughunt:    "Nobody has hunted the latest change for bugs. An agent has to.",
	gate.CodeHuntUncommitted: "There are uncommitted changes the bug hunt did not read.",
	gate.CodeNeedsClosing:    "A last bug hunt over the whole change is still owed.",
	gate.CodeOpenBlocker:     "The last bug hunt found a serious fault that is not settled.",
	gate.CodeVerdictSendBack: "The review sent the work back, so it may not go on.",
}

// fillCodes are the refusals an empty field is the reason for.
var fillCodes = []string{gate.CodeMissingField, gate.CodeMissingOutcome, gate.CodeMissingProduces, gate.CodeShortPathJump,
	gate.CodeNeedsQuestion, gate.CodeNeedsReason, gate.CodeNeedsRedTest}

// plainRefusals is every reason of vs, each in words, with the field that
// cures it where an empty one does.
func plainRefusals(t *ticket.Ticket, vs gate.Violations) []web.Refusal {
	out := make([]web.Refusal, 0, len(vs))
	for _, v := range vs {
		r := web.Refusal{Text: plainWords[v.Code], Detail: v.Message}
		if r.Text == "" {
			r.Text, r.Detail = v.Message, ""
		}
		if slices.Contains(fillCodes, v.Code) && isTyped(v.Field) && !gate.Filled(t, v.Field) {
			r.Field = v.Field
		}
		out = append(out, r)
	}
	return out
}
