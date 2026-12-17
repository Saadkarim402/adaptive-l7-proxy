# AGENTS.md — Working Agreement for `adaptive-l7-proxy`

This file is the source of truth for how we collaborate in this repository across all sessions.

## 1. Collaboration & Git Workflow
- **Component-wise collaborative pairing:** No weekly schedule deadlines and no `[BUILD MYSELF]` stub-only split. We implement every component **together**, verify `make lint test race`, and walk through the code file-by-file so every concept is crystal clear.
- **Work directly on `main`:** Do not create separate branches per week or per ticket. Commit cleanly per component on `main` (e.g., `feat(balancer): ...`) and push to `origin/main`.
- **3-Step Cadence per Component:**
  1. **Pre-Flight Overview** (what problem it solves, design, edge cases) + **Interactive HTML Playground** for complex concepts (`balancer`, `breaker`, `ratelimit`, `adaptive`).
  2. **Implement & Verify:** Write clean, well-commented code + tests and run `make lint test race`.
  3. **Walkthrough & Living Diagrams:** Explain every file + update both the living HLD/LLD GUI and the Obsidian vault.

## 2. Living Diagrams & Obsidian Notes (Mandatory After Every Component)
1. **Living HLD / LLD / System Map GUI:** Update `docs/architecture.html` (and the session's `architecture-built-so-far.html` artifact) in one place after every completed component so **System Map**, **HLD (Till Now)**, and **LLD (Till Now)** always reflect everything built so far.
2. **Obsidian Component Note:** Create/update a note inside `notes/l7-proxy/` with native **Mermaid diagrams** for the component, and link it in `notes/l7-proxy/README.md`.

## 3. Naming & v1 Scope
- **Go module:** `github.com/Saadkarim402/adaptive-l7-proxy`
- **Main binary:** `cmd/proxy/main.go`
- **Example config:** `configs/proxy.example.yaml`
- **Prometheus metric prefix:** `proxy_*`
- **Shed/limiter reason header:** `X-Proxy-Reason`
- **Strict v1 scope:** GCRA only; `http`/`https` upstreams only (no `h2c`, no `x/net/http2`); Prometheus + Jaeger only (no Grafana); chaos E1–E4; benchmarks B0–B7.

## 4. Engineering & Quality Rules
- **Size limits:** Files ≤ 400 lines, functions ≤ 60 lines. No `utils`/`common`/`helpers`/`base` packages.
- **Strict error handling:** Wrap with `%w`; sentinel errors + `errors.Is/As`; no ignored errors without `// why:` comment.
- **Concurrency hygiene:** Every goroutine has an owner and stop path (`ctx`/close). No `time.Sleep` in unit tests (use `internal/clock` fake clock). `goleak` where applicable.
- **Dependency isolation (`depguard`):** Core packages (`ratelimit`, `adaptive`, `breaker`, `balancer`) import stdlib + `internal/clock` **only**.
- **Mandatory gate:** `make lint test race` must be green before moving to the next component.
