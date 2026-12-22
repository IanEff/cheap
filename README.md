# cHeap: a low-effort alternative to wrestling with Kubernetes

<img src="internal/web/static/logo.svg" alt="A gopher in a sheep costume" width="96" align="right">

The launch page for Heap, the Recurse Center's community Kubernetes cluster. Log in with your RC account, make your sandbox, launch a container, and it's at an HTTPS URL a few seconds later.

cHeap has no rights in the cluster at all. Every call it makes to Kubernetes carries the logged-in person's own id token from batchmate.id, the same kind of token kubectl sends, so the API server sees `rc:<RC id>` and the cluster's RBAC and admission policies decide what that person may do. Its pod mounts no ServiceAccount token.

An earlier version impersonated each user instead. Kubernetes can't limit a ServiceAccount to impersonating some users and not others, and Heap has users such as `system:kube-controller-manager` that can read every Secret, so whoever held cHeap's token could have become them. With each person's own token, a leak exposes only the sessions open at the time.

## What it does

| Page action | What cHeap asks Kubernetes for, with your token |
|---|---|
| Make my sandbox | Create HeapSandbox `u-<your RC id>` |
| Launch | Create ConfigMap `cheap-<name>` holding the app's `app.yaml`, then the Deployment, Service and HTTPRoute heap-k8s's chart renders from it |
| The app list | List those ConfigMaps and the app's Deployments, HTTPRoutes and pods, every three seconds |
| Logs | The last 200 lines of the app's newest pod |
| app.yaml | Read the ConfigMap |
| Delete | Delete the ConfigMap; the garbage collector removes what it owns |
| Keep it | Read the ConfigMap and the Databases the app uses, then mark it kept. The pull request is the merge bot's, not yours: see below |
| Make a database | Create a db-operator `Database` in `u-<your RC id>`, as heap-k8s's `docs/postgres.md` describes it |
| Connect | Read `DATABASE_URL` from the database's Secret, `<name>-creds`, shown only when you ask |
| Protect, Unprotect, Delete | Patch or delete the `Database`. Deleting a protected one leaves its data in Postgres |

An app is an `app.yaml`, the same file heap-k8s's `apps/<name>/` holds. cHeap renders it with heap-k8s's own `charts/rc-app-template`, so the chart's schema and checks decide what a sandbox app may be, exactly as they do for a kept one: a pinned image with its registry, never `:latest`, and none of the platform's hosts. Of what the chart renders, cHeap creates only Deployments, Services, HTTPRoutes and volume claims. The rest (quota, default limits, network policy, owners) the HeapSandbox already has. The app is at `https://<name>-u-<your RC id>.k8s.cluster.recurse.com`, or at the host you gave it.

heap-k8s is private and cHeap is public, so cHeap never carries a copy of the chart. On Heap it reads `charts/rc-app-template` from heap-k8s through the merge bot's token, checks every five minutes whether it has changed, and keeps the last copy if GitHub is unreachable. Locally, `CHEAP_CHART_DIR` points it at a checkout instead.

HeapSandbox is a kro kind defined in heap-k8s's `platform/heapapp`. cHeap no longer makes HeapApps. One made by an older cHeap keeps running, and cHeap doesn't list it; `kubectl delete heapapp` removes it.

A database is a db-operator `Database` in Heap's shared Postgres cluster, made from one definition (`databases.Manifest`): the `community` instance, cloned from `heap_template` for pgvector and PostGIS, with `DATABASE_URL` and libpq's `PG*` variables in its Secret. Pick one on the launch form and the app's `app.yaml` loads that Secret.

Keep it makes a sandbox app permanent. cHeap renders the app's `app.yaml` as Argo CD will, as `apps/<name>` in `app-<name>`, and stops there if the chart refuses it. Otherwise the merge bot commits the same file to heap-k8s, with a `database-<db>.yaml` beside it for each database the app loads, opens a pull request and merges it, using `CHEAP_GITHUB_TOKEN`. A kept database is new, empty and protected: nothing is copied from the sandbox's. Argo CD deploys it as `app-<name>` at `https://<name>.k8s.cluster.recurse.com`. cHeap refuses a name heap-k8s already has, and merges only the pull requests it opened. The sandbox copy keeps running until you delete it.

## Login

batchmate.id, the OIDC gateway in front of recurse.com, with a confidential client. batchmate.id requires PKCE on every authorize request, so every login carries an S256 challenge, plus state and a nonce. cHeap accepts only id tokens whose `idp_issuer` is `https://www.recurse.com`, and takes the RC id from `idp_subject`.

The id token, its expiry and the refresh token stay in cHeap's memory, in the session; the browser holds only a random session id. cHeap refreshes the id token two minutes before it expires. If batchmate.id gives no refresh token, or a refresh fails, the next page sends you to log in again. Sessions last at most eight hours. A restart logs everyone out, and cHeap runs as one replica.

The API server has to accept tokens issued to cHeap's client. On Heap, cluster-config lists it in `k3s_oidc_extra_audiences`.

Every POST must come from cHeap's own origin (`http.CrossOriginProtection`), and the Content-Security-Policy allows only cHeap's own scripts and styles.

## Running it

| Variable | Default | |
|---|---|---|
| `CHEAP_URL` | `http://localhost:8090` | Where browsers reach cHeap; the redirect is this plus `/callback` |
| `CHEAP_LISTEN` | `:8090` | |
| `CHEAP_ISSUER` | `https://batchmate.id` | |
| `CHEAP_OIDC_CLIENT_ID` | none | |
| `CHEAP_OIDC_CLIENT_SECRET` | none | On Heap, Secret `cheap/cheap-oidc`, from cluster-config's ansible-vault |
| `CHEAP_GITHUB_TOKEN` | none | The merge bot's token. Without it there's no Keep it button. On Heap, Secret `cheap/cheap-github`, from cluster-config's ansible-vault |
| `CHEAP_GITHUB_REPO` | `recursecenter/heap-k8s` | Where Keep it opens pull requests |
| `CHEAP_GITHUB_API` | `https://api.github.com` | |
| `CHEAP_CHART_DIR` | none | A directory holding `charts/rc-app-template`. Without it cHeap reads the chart from heap-k8s with `CHEAP_GITHUB_TOKEN`; with neither, nobody can launch |

In the cluster it finds the API server from `KUBERNETES_SERVICE_HOST` and trusts the CA at `CHEAP_KUBE_CA` (default `/etc/cheap/kube-ca/ca.crt`, the `kube-root-ca.crt` ConfigMap). Outside, it takes the server and CA from `KUBECONFIG` and drops that file's credentials.

```sh
cp .env.example .env   # fill in the secret and KUBECONFIG
task run   # CHART_DIR=<dir> if heap-k8s isn't checked out beside cHeap
```

The image cross-compiles, so an arm64 laptop builds Heap's amd64 image natively. Every merge to `main` builds both platforms in GitHub Actions (`.github/workflows/image.yml`), pushes `ghcr.io/ianeff/cheap:<short sha>`, and puts the line for heap-k8s's `platform/cheap/manifests/cheap.yaml` in the run's summary. `task image` does the same from a laptop and prints that line. Deploying is a heap-k8s pull request that changes it.

## Working on it

`task ci` (or just `task`) is the bar: gofmt, `go vet`, golangci-lint, govulncheck, the tests under `-race` in shuffled order, and a build. GitHub Actions runs the same tasks on every pull request. `task --list` has the rest.

`cmd/cheap` is a shim. Everything else is a package under `internal/`, in three layers. Connections each talk to one outside system and know nothing of cHeap's features. Features are what a Recurser does, as plain Go, with no HTTP. `web` turns requests into feature calls.

| Layer | Package | What it owns | Never |
|---|---|---|---|
| Wiring | `internal/cheap` | `Config` from the environment; `Run` builds the connections and serves | Has logic of its own |
| Connection | `internal/login` | The batchmate.id login with PKCE; sessions and token refresh, in memory; `User` | Knows what a sandbox is |
| Connection | `internal/kube` | The API server as one person: `Cluster.As(token)` | Holds a credential of its own, or names a Heap kind |
| Connection | `internal/github` | The merge bot: reads heap-k8s, opens and merges the Keep it pull request | Merges a pull request it didn't open |
| Connection | `internal/appchart` | heap-k8s's `charts/rc-app-template`: loading it from heap-k8s or a directory, rendering an `app.yaml` with it | Ships a copy of the chart |
| Feature | `internal/sandbox` | The HeapSandbox: its name, its state, making it | |
| Feature | `internal/apps` | An app as an `app.yaml` in a ConfigMap: launch, list, delete, logs | Creates anything the HeapSandbox already has |
| Feature | `internal/databases` | Postgres: a db-operator `Database`, its state, its Secret | Copies data anywhere |
| Feature | `internal/keep` | Keep it, from the sandbox to heap-k8s: gathers each feature's files and has the bot commit them | Creates anything in the cluster |
| HTTP | `internal/web` | Routes, one handlers file and one template per feature, `static/` | Reaches the cluster except through a feature |

A new feature is a package beside `apps`, a handlers file and a template in `web`, and one line in `web.Handler`.

The shape is John Arundel's, from *The Power of Go: Tools*: `main` does as little as possible, and a client takes its base URL and `*http.Client` as fields so a test can hand it a fake. Tests sit in external `_test` packages, so they see only what a caller sees, and their names are sentences, after *The Power of Go: Tests* (`TestKeep_RefusesAnAppTheChartWouldRefuseWithoutCommittingAnything`). Features are tested against client-go's fake clients, built by `internal/kube/kubefake`, and a stand-in chart written for the tests (`internal/appchart/appcharttest`), since the real one can't be in a public repo; `web` against a fake login and cluster. `CHEAP_CHART_DIR=<dir> go test ./internal/appchart` also renders the real chart. The fake GitHub in `internal/github` is an `http.RoundTripper`, so the merge retries run on `testing/synctest`'s clock.

`internal/login` has no tests yet.

## Feedback

Bugs and requests go in [this repo's issues](https://github.com/IanEff/cheap/issues). Say what you launched (name and image) and what the page showed you; the status column carries the HeapApp's own message, so paste that too. Questions about Heap itself, such as quotas, the cluster's policies or why an image won't run as non-root, belong in the heap community cluster channel on RC's Zulip, where the people who run the cluster will see them.
