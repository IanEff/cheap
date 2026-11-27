# cHeap

<img src="static/logo.svg" alt="A gopher in a sheep costume" width="96" align="right">

The launch page for Heap, the Recurse Center's community Kubernetes cluster. Log in with your RC account, make your sandbox, launch a container, and it's at an HTTPS URL a few seconds later.

cHeap holds no rights over anyone's apps. Every call it makes to Kubernetes impersonates the person logged in, as `rc:<RC id>` in the groups `batchmate:recursers` and `system:authenticated`, so the cluster's RBAC and admission policies decide what each person may do, the same as for `kubectl`. It never acts as `heap:admins`, so an admin using cHeap has a Recurser's rights.

## What it does

| Page action | What cHeap asks Kubernetes for, as you |
|---|---|
| Make my sandbox | Create HeapSandbox `u-<your RC id>` |
| Launch | Create a HeapApp in `u-<your RC id>` |
| The app list | List HeapApps there, every three seconds |
| Logs | The last 200 lines of the app's newest pod |
| Delete | Delete the HeapApp; kro removes what it made |

HeapApp and HeapSandbox are kro kinds defined in heap-k8s's `platform/heapapp`, which says what they make and which policies guard them. cHeap only writes the fields they have.

## Login

batchmate.id, the OIDC gateway in front of recurse.com, with a confidential client. batchmate.id requires PKCE on every authorize request, so every login carries an S256 challenge, plus state and a nonce. cHeap accepts only id tokens whose `idp_issuer` is `https://www.recurse.com`, and takes the RC id from `idp_subject`.

Sessions live in memory for eight hours. A restart logs everyone out, and cHeap runs as one replica.

Every POST must come from cHeap's own origin (`http.CrossOriginProtection`), and the Content-Security-Policy allows only cHeap's own scripts and styles.

## Running it

| Variable | Default | |
|---|---|---|
| `CHEAP_URL` | `http://localhost:8090` | Where browsers reach cHeap; the redirect is this plus `/callback` |
| `CHEAP_LISTEN` | `:8090` | |
| `CHEAP_ISSUER` | `https://batchmate.id` | |
| `CHEAP_OIDC_CLIENT_ID` | none | |
| `CHEAP_OIDC_CLIENT_SECRET` | none | On Heap, Secret `cheap/cheap-oidc`, from cluster-config's ansible-vault |

In the cluster it uses its ServiceAccount, which may impersonate users and only the two groups above. Outside, it uses `KUBECONFIG`, whose credentials must be allowed to impersonate.

```sh
cp .env.example .env   # fill in the secret and KUBECONFIG
set -a; . ./.env; set +a
go run .
```

The image cross-compiles, so an arm64 laptop builds Heap's amd64 image natively; the Dockerfile has the `buildx` line.
