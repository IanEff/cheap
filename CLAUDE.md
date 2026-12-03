# cheap

Long-running service: the launch page for Heap, RC's community Kubernetes cluster. Module `github.com/IanEff/cheap`. The README's "Working on it" section has the package map; read it before adding a file.

## Commands

```sh
task              # = task ci: fmt-check, vet, lint, vulncheck, race, build
task run          # reads .env; renders with CHART_DIR (default ../heap-k8s/charts/rc-app-template)
task test:chart   # the real chart, not the stand-in
task image        # both platforms to ghcr.io/ianeff/cheap:<short sha>, then the heap-k8s pin
task --list       # the rest
go test ./internal/apps -run TestProblem
```

## Definition of done

- `task ci` is green. CI (`.github/workflows/ci.yml`) runs the same tasks.

## cHeap's rules

- cHeap holds no cluster credential. Every Kubernetes call goes through a `kube.Client`, made by `Cluster.As` with the logged-in person's own id token. Never mount a ServiceAccount token or add impersonation. The merge bot (`internal/github`) is the one thing that acts as cHeap.
- Three layers: connections (`login`, `kube`, `github`) know no features; features (`sandbox`, `apps`, `databases`, `keep`, …) have no HTTP; `web` calls features and never `kube` directly. A new feature is a new package plus a handlers file and template in `web`.
- A feature's thing has one definition that can go two places: created in the sandbox with the person's token, or committed beside `app.yaml` by `keep` with the bot's (`databases.Manifest` is the pattern). A feature that should survive Keep it gives `keep` its file.
- heap-k8s is private and this repo is public: never copy anything from heap-k8s into it. Tests use `internal/appchart/appcharttest`'s stand-in chart.
- `cmd/cheap` stays a shim. Behaviour goes in a package under `internal/`, tested from a `_test` package. Features are tested against `internal/kube/kubefake`.
- A client of anything outside (GitHub, a registry, Prometheus) takes its base URL and `*http.Client` as fields, as `github.Bot` does, so a test hands it a fake.
- Test names are sentences: `TestThing_DoesWhatUnderWhichCondition`.
- Messages written for a person are strings (`apps.Problem`) or a `keep.Refusal`, never `errors.New` text.
- The repo is public. Before every push, check that nothing from `.env` is in `git ls-files`.

## Go house rules

- Errors: wrap with `%w`, compare with `errors.Is` / `errors.As`, combine with `errors.Join`. Package-level `var ErrFoo = errors.New(...)` for sentinels.
- Never return a typed-nil pointer as an `error`; return literal `nil`.
- Accept interfaces, return structs. Interfaces are consumer-defined, not shipped with the implementation.
- `context.Context` is the first parameter, never a struct field. Thread it through; no `context.Background()` deep in call chains.
- Run `go test -race` for concurrency. Use `testing/synctest` for deterministic time and concurrency tests.
- Use stdlib: `any`, builtins (`min`/`max`/`clear`), `log/slog`, `slices`/`maps` over hand-rolled loops.
- Don't guess signatures or find-replace blindly; use `go doc` or gopls.

## Service shape

- Logs go through `slog`'s text handler on stderr (`cmd/cheap/main.go`); no `fmt.Println`.
- Shutdown is driven by `signal.NotifyContext`; new long-running work selects on `ctx.Done()` and exits cleanly.
