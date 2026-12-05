// Package gate is a placeholder: the check queue is designed, not built (docs/architecture.md). Once built it grants
// gate.acquire control requests from all sessions in order, at most BACKEND_GATE_CONCURRENCY at a time (default 1),
// and tells waiting sessions their position with gate.update commands; in memory, so after a Flow restart flowd
// raises the pending requests again. Today nothing raises gate.acquire, sends gate.update or reads
// BACKEND_GATE_CONCURRENCY. Owner: sessions area.
package gate
