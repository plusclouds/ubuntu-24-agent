## graphify

This project has a knowledge graph at graphify-out/ with god nodes, community structure, and cross-file relationships.

Rules:
- For codebase questions, first run `graphify query "<question>"` when graphify-out/graph.json exists. Use `graphify path "<A>" "<B>"` for relationships and `graphify explain "<concept>"` for focused concepts. These return a scoped subgraph, usually much smaller than GRAPH_REPORT.md or raw grep output.
- If graphify-out/wiki/index.md exists, use it for broad navigation instead of raw source browsing.
- Read graphify-out/GRAPH_REPORT.md only for broad architecture review or when query/path/explain do not surface enough context.
- After modifying code, run `graphify update .` to keep the graph current (AST-only, no API cost).
- **Always** prefer graphify commands over raw `grep`, `find`, or file browsing when answering questions about this codebase.

## Versioning

The agent's reported version (heartbeat, `agent.version` command, `--version` CLI flag, `plsctl version`) must always equal the GitHub release tag it shipped in.

Rules:

- Never hardcode a version string anywhere in the codebase. All version reporting must read `config.AgentVersion` (`internal/config/config.go`), which is a `var` (not `const`) specifically so `-ldflags -X` can override it at build time.
- The Makefile already wires this correctly: `VERSION := git describe --tags --always --dirty`, injected via `-ldflags -X github.com/plusclouds/ubuntu-agent/internal/config.AgentVersion=$(VERSION)` in both `build-linux` and `build-windows`.
- Release binaries (`plusclouds.linux`, `plusclouds.windows`) must be built with `make build-linux` / `make build-windows` (or `make build-all`) from a clean checkout **at the exact tagged commit** — not before tagging, not from a dirty working tree — so `git describe --tags` resolves to the plain tag (e.g. `v2.3.5`) instead of a `-dirty` or commit-suffixed value.
- If a new place ever needs to report the agent's version, wire it to `config.AgentVersion` rather than introducing a new literal.
