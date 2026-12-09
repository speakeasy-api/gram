// Package batchrepo holds the transcript store's pipelined sqlc queries. They
// live apart from transcriptstore/repo because a batch query adds SendBatch to
// the generated DBTX, which the chat repository's DBTX that callers pass to the
// store does not have. It lives inside transcriptstore/internal, so only the
// store can call it and keep each project's encrypted transcripts.
package batchrepo
