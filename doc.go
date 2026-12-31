// Package librewrap contains the librewrap gateway and its command.
//
// librewrap is a local OpenAI-compatible HTTP proxy and router for OpenCode
// and other OpenAI-compatible clients. It provides free-tier failover, named
// budget limits, explicit paid tiers, sticky sessions and usage metrics from
// a single Go binary without Docker. The executable lives in cmd/librewrap;
// configuration, architecture and usage are documented in the repository
// README and docs/ARCH.md.
package librewrap
