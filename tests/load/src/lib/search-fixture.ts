// The fixture of the search load test, for the script that builds it and the k6 scenario that searches it.

// The words of the file names.
export const WORDS = ['report', 'budget', 'invoice', 'meeting', 'notes', 'plan', 'photo', 'contract', 'draft', 'summary']
// The words, and starts of words being typed.
export const QUERIES = [...WORDS, 'rep', 'budg', 'inv', 'meet', 'contr']

export function readLevels(raw?: string): number[] {
  const levels = (raw || '1,10,200').split(',').map(Number)
  if (!levels.every((l, i) => Number.isSafeInteger(l) && l > (levels[i - 1] ?? 0))) {
    throw new Error('SEARCH_LEVELS must be increasing drive counts')
  }
  return levels
}

// The group of a member, by its position: perLevel members for each drive count, then those who hold only
// the big drive (drives 0).
export function memberGroup(position: number, levels: number[], perLevel: number): { drives: number, group: string } {
  const drives = levels[Math.floor(position / perLevel)] ?? 0
  return { drives, group: drives ? String(drives) : 'big' }
}

// Drive i goes to the groups of more than i drives.
export function driveGroups(drive: number, levels: number[]): string[] {
  return levels.filter(level => level > drive).map(String)
}
