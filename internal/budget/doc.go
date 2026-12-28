// Package budget enforces persistent daily and monthly spending caps.
//
// REQ-BUDGET-001: a request must Reserve an upper-bound estimate before any
// paid upstream call; over-limit reservations fail closed.
// REQ-BUDGET-002: reservations are released and actual cost is committed
// synchronously; the JSON ledger is replaced atomically.
// REQ-BUDGET-003: the ledger is bound to one currency; mismatches are errors.
package budget
