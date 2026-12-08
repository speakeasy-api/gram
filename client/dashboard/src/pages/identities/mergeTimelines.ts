import type { AuditLog } from "@gram/client/models/components/auditlog.js";

/**
 * Several feeds, each newest first, as one timeline newest first. A feed with
 * more pages than it returned says nothing about the time below its oldest
 * row, so another feed's rows older than that are left out: they would stand
 * in front of newer rows the first feed has not sent. A feed's own rows are
 * always kept, whatever order its page holds them in. `truncated` says
 * whether the timeline may be missing rows: feeds page in the order events
 * were recorded, so an unsent row can still be newer than one shown.
 */
export function mergeTimelines(
  feeds: { logs: AuditLog[]; nextCursor?: string | undefined }[],
): { rows: AuditLog[]; truncated: boolean } {
  // The oldest time each feed with more pages has covered.
  const covered = feeds.map((feed) =>
    feed.nextCursor && feed.logs.length > 0
      ? Math.min(...feed.logs.map((log) => log.createdAt.getTime()))
      : -Infinity,
  );
  const kept = feeds.flatMap((feed, index) =>
    feed.logs.filter((log) =>
      covered.every(
        (since, other) => other === index || log.createdAt.getTime() >= since,
      ),
    ),
  );
  const rows = kept.sort(
    (a, b) => b.createdAt.getTime() - a.createdAt.getTime(),
  );
  return {
    rows,
    truncated: feeds.some(
      (feed) => feed.nextCursor !== undefined && feed.nextCursor !== "",
    ),
  };
}
