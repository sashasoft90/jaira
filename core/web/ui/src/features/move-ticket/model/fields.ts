const LABELS: Record<string, string> = {
  goal: 'Goal',
  context: 'Context',
  'definition-of-done': 'Definition of done, one item per line',
  plan: 'Plan, one step per line',
  question: 'The question that holds the work up',
  'blocked-reason': 'What it is waiting for',
  'outcome-what': 'What was changed',
  'outcome-why': 'Why it was needed',
  'outcome-resolves': 'How it meets the definition of done',
};

export const fieldLabel = (field: string) => LABELS[field] ?? field;
