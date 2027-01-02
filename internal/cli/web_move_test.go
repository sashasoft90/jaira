package cli

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BeMuCa/jaira/core/phone"
	"github.com/BeMuCa/jaira/core/ticket"
	"github.com/BeMuCa/jaira/core/web"
)

// moveBoard is a phone board with one more ticket, which lies in backlog.
func moveBoard(t *testing.T) (*phoneBoard, string) {
	t.Helper()
	b := newPhoneBoard(t)
	id := createTicket(t, b.dir, "Move me", "--mine")
	b.cli("pull", id)
	return b, id
}

func (b *phoneBoard) detail(id string) web.TicketDetail {
	b.t.Helper()
	var got web.TicketDetail
	webGet(b.t, b.page, "/api/tickets/"+id, &got)
	return got
}

// move signs a move of the ticket on the registered device.
func (b *phoneBoard) move(m web.Move) *httptest.ResponseRecorder {
	b.t.Helper()
	body, err := json.Marshal(m)
	if err != nil {
		b.t.Fatal(err)
	}
	b.n++
	return b.post("/api/changes", b.device.Change(b.open, phone.Change{ID: strings.Repeat(string(rune('a'+b.n)), 32), Kind: "move", Body: body, At: time.Now().Unix()}))
}

func refusals(t *testing.T, w *httptest.ResponseRecorder) []web.Refusal {
	t.Helper()
	var got struct{ Refused []web.Refusal }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 409 || len(got.Refused) == 0 {
		t.Fatalf("want a refusal: %d %s", w.Code, w.Body)
	}
	return got.Refused
}

func laneIDs(m *web.Moves) []string {
	var out []string
	for _, l := range m.Lanes {
		out = append(out, l.ID)
	}
	return out
}

func TestTheTicketViewNamesItsLanesAndASignedMoveMakesOne(t *testing.T) {
	b, id := moveBoard(t)
	d := b.detail(id)
	if d.Move == nil || !slices.Contains(laneIDs(d.Move), "in-progress") || slices.Contains(laneIDs(d.Move), d.Lane) {
		t.Fatalf("move = %+v", d.Move)
	}
	if w := b.move(web.Move{Ticket: id, To: "in-progress", Stand: d.Move.Stand}); w.Code != 200 {
		t.Fatalf("move: %d %s", w.Code, w.Body)
	}
	if got := b.detail(id).Lane; got != "in-progress" {
		t.Fatalf("lane = %s", got)
	}
}

// Every reason comes at once, and the empty fields it names can be typed in.
func TestARefusedMoveNamesEveryReasonAndTakesTheMissingFields(t *testing.T) {
	b, id := moveBoard(t)
	b.cli("move", id, "--to", "in-progress")
	d := b.detail(id)
	got := refusals(t, b.move(web.Move{Ticket: id, To: "review", Stand: d.Move.Stand}))
	var fields []string
	for _, r := range got {
		if r.Text == "" || strings.Contains(r.Text, "jaira ") {
			t.Errorf("not plain words: %+v", r)
		}
		fields = append(fields, r.Field)
	}
	fill := map[string]string{"outcome-what": "a", "outcome-why": "b", "outcome-resolves": "c"}
	for f := range fill {
		if !slices.Contains(fields, f) {
			t.Fatalf("%s is not asked for: %+v", f, got)
		}
	}
	d = b.detail(id)
	if d.Lane != "in-progress" {
		t.Fatalf("a refused move moved it to %s", d.Lane)
	}
	if w := b.move(web.Move{Ticket: id, To: "review", Stand: d.Move.Stand, Fill: fill}); w.Code != 200 {
		t.Fatalf("filled: %d %s", w.Code, w.Body)
	}
	if got := b.detail(id).Lane; got != "review" {
		t.Fatalf("lane = %s", got)
	}
}

// A field that holds something is not replaced, and a fill changes no field the
// gate does not ask for.
func TestAFillReplacesNothing(t *testing.T) {
	b, id := moveBoard(t)
	for field, v := range map[string]string{"goal": "other", "status": "done", "assignee": "eve"} {
		d := b.detail(id)
		if w := b.move(web.Move{Ticket: id, To: "in-progress", Stand: d.Move.Stand, Fill: map[string]string{field: v}}); w.Code == 200 {
			t.Fatalf("%s was written: %s", field, w.Body)
		}
	}
	if d := b.detail(id); d.Lane != "backlog" || d.Goal != "g" {
		t.Fatalf("detail = %+v", d)
	}
}

func TestNothingMovesWithoutADevicesSignature(t *testing.T) {
	b, id := moveBoard(t)
	d := b.detail(id)
	body, _ := json.Marshal(web.Move{Ticket: id, To: "in-progress", Stand: d.Move.Stand})
	for _, c := range []struct{ method, path, host, origin string }{
		{"POST", "/api/changes", "127.0.0.1:7420", "http://127.0.0.1:7420"},
		{"POST", "/api/changes", "127.0.0.1:7420", ""},
		{"POST", "/api/changes", phoneHost, "https://" + phoneHost},
		{"POST", "/api/tickets/" + id + "/move", "127.0.0.1:7420", ""},
		{"PATCH", "/api/tickets/" + id, "127.0.0.1:7420", ""},
	} {
		r := httptest.NewRequest(c.method, c.path, strings.NewReader(string(body)))
		r.Host = c.host
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		w := httptest.NewRecorder()
		b.page.ServeHTTP(w, r)
		if w.Code == 200 {
			t.Errorf("%+v answered %d %s", c, w.Code, w.Body)
		}
	}
	if got := b.detail(id).Lane; got != "backlog" {
		t.Fatalf("lane = %s", got)
	}
}

func TestATicketAPersonDecidesOnIsNotMovedFromTheTicketView(t *testing.T) {
	b, _ := moveBoard(t)
	d := b.detail(b.id) // in signoff
	if len(d.Move.Lanes) != 0 || !strings.Contains(d.Move.Why, "Give back") {
		t.Fatalf("move = %+v", d.Move)
	}
	for _, to := range []string{"done", "in-progress"} {
		if w := b.move(web.Move{Ticket: b.id, To: to, Stand: d.Move.Stand}); w.Code != 409 {
			t.Errorf("to %s: %d %s", to, w.Code, w.Body)
		}
	}
	if got := b.detail(b.id).Lane; got != "signoff" {
		t.Fatalf("lane = %s", got)
	}
}

func TestAMoveOnAnOlderStateMovesNothing(t *testing.T) {
	b, id := moveBoard(t)
	d := b.detail(id)
	b.cli("note", id, "somebody else was here")
	w := b.move(web.Move{Ticket: id, To: "in-progress", Stand: d.Move.Stand})
	if w.Code != 409 || !strings.Contains(w.Body.String(), "changed since you opened it") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	now := b.detail(id)
	if now.Lane != "backlog" || now.Move.Stand == d.Move.Stand || len(now.Notes) == 0 {
		t.Fatalf("detail = %+v", now)
	}
}

// A ticket with no file here is moved on its ref, and the remote takes it.
func TestATicketOnItsRefAloneIsMoved(t *testing.T) {
	b := newPhoneBoard(t)
	id := createTicket(t, b.dir, "Only a ref", "--mine")
	d := b.detail(id)
	if d.Place != "ref" {
		t.Fatalf("the ticket lies on %s", d.Place)
	}
	w := b.move(web.Move{Ticket: id, To: "in-progress", Stand: d.Move.Stand})
	var got web.MovedTicket
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || got.Unsent != "" || got.Local {
		t.Fatalf("move: %d %s", w.Code, w.Body)
	}
	if after := b.detail(id); after.Lane != "in-progress" || after.Place != "ref" {
		t.Fatalf("detail = %+v", after)
	}
}

func TestAParkingAndAQuestionLaneAreOfferedAndTakeWhatTheyAskFor(t *testing.T) {
	b, id := moveBoard(t)
	d := b.detail(id)
	if !slices.Contains(laneIDs(d.Move), "blocked") {
		t.Fatalf("lanes = %v", laneIDs(d.Move))
	}
	got := refusals(t, b.move(web.Move{Ticket: id, To: "blocked", Stand: d.Move.Stand}))
	if got[0].Field != "blocked-reason" {
		t.Fatalf("refusal = %+v", got)
	}
	d = b.detail(id)
	if w := b.move(web.Move{Ticket: id, To: "blocked", Stand: d.Move.Stand, Fill: map[string]string{"blocked-reason": "the vendor"}}); w.Code != 200 {
		t.Fatalf("filled: %d %s", w.Code, w.Body)
	}
}

// The plan is a checklist in the body: typed steps become one, not a field.
func TestAMissingPlanIsFilledAsAChecklist(t *testing.T) {
	b, id := moveBoard(t)
	d := b.detail(id)
	b.move(web.Move{Ticket: id, To: "in-progress", Stand: d.Move.Stand, Fill: map[string]string{"plan": "first\nsecond"}})
	g.dir = b.dir
	s, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if v, _, _ := got.Doc().Scalar("plan"); v != "" || len(got.PlanItems) != 2 {
		t.Fatalf("plan field %q, items %+v", v, got.PlanItems)
	}
}

// The commit lies on the ticket's branch alone, in its own worktree.
func TestAMoveAsksGitInTheTicketsWorktree(t *testing.T) {
	b, id := moveBoard(t)
	b.cli("move", id, "--to", "in-progress", "--what", "a", "--why", "b", "--resolves", "c")
	b.cli("dod", id, "1", "--done", "--proof", "x")
	low := strings.ToLower(ticket.Handle(id))
	tree := filepath.Join(filepath.Dir(b.dir), "work-"+low)
	gitRun(t, b.dir, "worktree", "add", "--quiet", "-b", "feat/"+low, tree)
	if err := os.WriteFile(filepath.Join(tree, "code.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, tree, "add", "code.txt")
	gitRun(t, tree, "commit", "--quiet", "-m", "feat("+ticket.Handle(id)+"): code")
	d := b.detail(id)
	if w := b.move(web.Move{Ticket: id, To: "done", Stand: d.Move.Stand}); w.Code != 200 {
		t.Fatalf("done: %d %s", w.Code, w.Body)
	}
}

// Somebody else's write is on the remote already: that is a refusal, not a move.
func TestAMoveThatLosesThePushIsRefused(t *testing.T) {
	ada, grace := twoBoards(t)
	id := createTicket(t, ada, "Raced", "--mine")
	if _, err := runAndSend(t, ada, "pull", id); err != nil {
		t.Fatal(err)
	}
	src, _ := pageOn(t, ada)
	d, err := src.Ticket(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"fetch"}, {"pull", id, "--steal"}, {"move", id, "--to", "todo"}} {
		if out, err := runAndSend(t, grace, args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	src, _ = pageOn(t, ada)
	got, err := src.MoveTicket(web.Move{Ticket: id, To: "in-progress", Stand: d.Move.Stand})
	if !errors.Is(err, web.ErrConflict) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

// A worktree removed without 'git worktree prune' answers no git question, so
// the ticket has none.
func TestAMoveIgnoresAWorktreeThatIsGone(t *testing.T) {
	for name, again := range map[string]bool{"no directory": false, "directory back": true} {
		t.Run(name, func(t *testing.T) { moveWithoutWorktree(t, again) })
	}
}

func moveWithoutWorktree(t *testing.T, again bool) {
	b, id := moveBoard(t)
	b.cli("move", id, "--to", "in-progress", "--what", "a", "--why", "b", "--resolves", "c")
	b.cli("dod", id, "1", "--done", "--proof", "x")
	low := strings.ToLower(ticket.Handle(id))
	tree := filepath.Join(filepath.Dir(b.dir), "work-"+low)
	gitRun(t, b.dir, "worktree", "add", "--quiet", "-b", "feat/"+low, tree)
	if err := os.WriteFile(filepath.Join(b.dir, "code.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, b.dir, "add", "code.txt")
	gitRun(t, b.dir, "commit", "--quiet", "-m", "feat("+ticket.Handle(id)+"): code")
	if err := os.RemoveAll(tree); err != nil {
		t.Fatal(err)
	}
	if again {
		// Something wrote there again: a directory, but no checkout.
		if err := os.MkdirAll(tree, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	refusedForNoWorktree(t, b, id)
}

// refusedForNoWorktree wants the move into done, which reads commits, refused
// with what to do instead, and nothing moved.
func refusedForNoWorktree(t *testing.T, b *phoneBoard, id string) {
	t.Helper()
	d := b.detail(id)
	got := refusals(t, b.move(web.Move{Ticket: id, To: "done", Stand: d.Move.Stand}))
	if len(got) != 1 || !strings.Contains(got[0].Text, "jaira move "+ticket.Handle(id)+" --to done") {
		t.Fatalf("refusal = %+v", got)
	}
	if lane := b.detail(id).Lane; lane != "in-progress" {
		t.Fatalf("lane = %s", lane)
	}
}

// The code lies on a branch named after another ticket: nothing here can be
// asked about it.
func TestAMoveThatReadsGitNeedsAWorktreeOfTheTicketsOwn(t *testing.T) {
	b, id := moveBoard(t)
	b.cli("move", id, "--to", "in-progress", "--what", "a", "--why", "b", "--resolves", "c")
	b.cli("dod", id, "1", "--done", "--proof", "x")
	tree := filepath.Join(filepath.Dir(b.dir), "work-other")
	gitRun(t, b.dir, "worktree", "add", "--quiet", "-b", "feat/other1", tree)
	if err := os.WriteFile(filepath.Join(tree, "code.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, tree, "add", "code.txt")
	gitRun(t, tree, "commit", "--quiet", "-m", "feat("+ticket.Handle(id)+"): code")
	refusedForNoWorktree(t, b, id)
}

// The commit names no ticket: only the ticket's file, committed with it in the
// worktree, ties the two.
func TestAMoveFindsCommitsThroughTheTicketsFileInItsWorktree(t *testing.T) {
	b, id := moveBoard(t)
	b.cli("move", id, "--to", "in-progress", "--what", "a", "--why", "b", "--resolves", "c")
	b.cli("dod", id, "1", "--done", "--proof", "x")
	g.dir = b.dir
	s, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	tk, err := s.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(b.dir, tk.Path)
	if err != nil {
		t.Fatal(err)
	}
	low := strings.ToLower(ticket.Handle(id))
	tree := filepath.Join(filepath.Dir(b.dir), "work-"+low)
	gitRun(t, b.dir, "worktree", "add", "--quiet", "-b", "feat/"+low, tree)
	for name, text := range map[string]string{rel: string(tk.Doc().Bytes()), "code.txt": "x"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(tree, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tree, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		gitRun(t, tree, "add", "-f", name)
	}
	gitRun(t, tree, "commit", "--quiet", "--no-verify", "-m", "code")
	d := b.detail(id)
	if w := b.move(web.Move{Ticket: id, To: "done", Stand: d.Move.Stand}); w.Code != 200 {
		t.Fatalf("done: %d %s", w.Code, w.Body)
	}
}

// asksGit answers for every move as the gate itself would ask, a lane of the
// board's own included.
func TestAsksGitWhereTheGateDoes(t *testing.T) {
	dir, _ := twoBoards(t)
	// A board fresh from init owes no hunt: the testing lane brings one.
	for id, keys := range map[string]string{
		"testing": "after: in-progress\nagentic: false\noutput-produces: [hunt-verdict]\nbugfix-skips: hunt-verdict\n",
		"ask":     "after: signoff\nagentic: false\nrequires-question: true\nrequires-commits: true\n",
		"park":    "after: signoff\nagentic: false\nrequires-blocked-reason: true\nrequires-human-exit: true\n",
	} {
		body := "---\nid: " + id + "\nname: " + id + "\nterminal: false\n" + keys + "---\n"
		if err := os.WriteFile(filepath.Join(dir, ".jaira", "lanes", id+".md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	id := createTicket(t, dir, "Ask git", "--mine")
	mustRun(t, dir, "pull", id)
	g.dir = dir
	s, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := s.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	env, err := envFor(s, loaded)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, from, to string
		short, want    bool
	}{
		{name: "starting work", from: "backlog", to: "in-progress"},
		{name: "a question", from: "in-progress", to: "human"},
		{name: "commits", from: "signoff", to: "done", want: true},
		{name: "the hunt", from: "review", to: "signoff", want: true},
		{name: "a question lane that wants commits", from: "in-progress", to: "ask", want: true},
		{name: "a parking lane a person releases", from: "in-progress", to: "park", want: true},
		{name: "short path, its size", from: "in-progress", to: "testing", short: true, want: true},
		{name: "short path, sent back", from: "signoff", to: "review", short: true},
		{name: "short path, a question", from: "in-progress", to: "human", short: true},
	} {
		tk := *loaded
		tk.Status = c.from
		if c.short {
			tk.ShortPath, tk.ShortPathWhy = "bugfix", "one word"
		}
		if got := asksGit(env, &tk, c.to); got != c.want {
			t.Errorf("%s: %s -> %s = %v, want %v", c.name, c.from, c.to, got, c.want)
		}
	}
}

// A board in a folder without git has no code a move could miss.
func TestUnderGit(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if underGit(sub) {
		t.Skip("the temporary folder lies in a git checkout")
	}
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: elsewhere"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !underGit(sub) {
		t.Error("a .git file above was not seen")
	}
}
