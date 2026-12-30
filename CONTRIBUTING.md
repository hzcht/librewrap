# Contributing

Thanks for helping librewrap. Keep changes small, focused and verifiable.

## Before opening a PR

Run the same gate as CI from the repository root:

```powershell
gofumpt -l .                         # must print nothing
go build ./...
go vet ./...
go test ./... -count=1
golangci-lint run ./...
gosec -quiet ./...
govulncheck ./...
go mod verify
deadcode ./...
gitleaks detect --source . --no-banner --redact
```

On Linux/WSL also run:

```bash
go test -race ./... -count=1
```

The extended layout, test helpers and extension guide are in
[`docs/DEVELOPMENT.md`](docs/DEVELOPMENT.md).

## Rules

- Never commit `config.yaml`, `.env`, `tokens.txt`, `.opencode/`, `data/` or
  generated backups. Use dummy values in tests.
- Preserve the invariants in [`docs/ARCH.md`](docs/ARCH.md): transport-only
  chat completions, no silent paid fallback, fail-closed named budgets, no
  secrets in logs/ledger/state.
- Add a test for every bug fix and new behavior.
- Update the matching docs (`README.md`, `README.ru.md`, `docs/`, `CHANGELOG.md`)
  in the same change.
- Use Conventional Commits in English, for example
  `fix(proxy): classify 402 insufficient_credits as billing_blocked`.

## Reporting provider changes

Free tiers and model IDs change often. Open a `provider:` issue with the date,
status code, affected model and a source URL instead of silently updating prices
without evidence.
