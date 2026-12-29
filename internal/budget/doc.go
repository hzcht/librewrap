// Package budget enforces persistent daily, monthly and named spending caps.
//
// REQ-BUDGET-001: a request reserves an upper-bound estimate before any paid
// upstream call; over-limit reservations fail closed. Named budgets write a
// durable pending entry to ledger v2 (fsync + atomic rename) and deny the call
// when the write fails.
// REQ-BUDGET-002: reservations are released and actual cost is committed
// synchronously; the JSON ledger is replaced atomically. Pending entries left by
// a crash are reconciled at startup: entries marked first_byte commit their
// estimate, the rest are released.
// REQ-BUDGET-003: the ledger is bound to one currency; mismatches are errors.
// Named budgets carry independent daily/monthly limits, day boundary (local or
// utc) and hard-stop behavior; legacy global Reserve/Commit remain available.
package budget
