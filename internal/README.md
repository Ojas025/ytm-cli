# Forked code

- `ytmusic/`, `cookies/` — forked from [ytmogo](https://github.com/jadilson12/ytmogo)
  (MIT, upstream commit a355dad, 2026-08-22), originally `internal/ytmusic` and
  `internal/cookies`. Import paths rewritten to `github.com/ojas/musicli/...`.
  Upstream license: see `YTMOGO-LICENSE`. Fix known gaps here: no cookie tests,
  no httptest integration tests, silent `writeCache` error in `client.go`.
