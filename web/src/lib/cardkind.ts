// Tells whether a card of this kind uses the approval card: a command, a program pin, or a
// change of a cron job.
export function isApprovalKind(kind: string): boolean {
  return kind === "approval" || kind === "pin" || kind === "script" || kind === "draft"
}
