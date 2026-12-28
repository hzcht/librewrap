// Package envfile loads KEY=VALUE files (for example the gitignored .env)
// into the process environment before configuration parsing.
//
// REQ-CONF-004: existing non-empty environment variables always win over file
// values; errors name the line and key but never include secret values.
// REQ-CONF-007: ReadMap parses the same format without mutating the process
// environment, for fresh-.env config reload and read-only diagnostics.
package envfile
