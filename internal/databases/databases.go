// Package databases is a Recurser's Postgres databases: db-operator
// Databases in Heap's shared CloudNativePG cluster, community (heap-k8s's
// platform/postgres and docs/postgres.md). db-operator makes the database
// and its user, both <namespace>-<name>, and writes the credentials to the
// Secret <name>-creds beside the Database. Nothing in them is backed up.
package databases

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"

	"github.com/IanEff/cheap/internal/kube"
)

// Resource is db-operator's Database kind. CloudNativePG has a Database kind
// too, in postgresql.cnpg.io; this isn't it.
var Resource = schema.GroupVersionResource{Group: "kinda.rocks", Version: "v1beta1", Resource: "databases"}

// Resources are every resource databases reads or writes, with its list
// kind: what a fake client needs to know.
var Resources = map[schema.GroupVersionResource]string{Resource: "DatabaseList"}

// SecretName is the Secret db-operator writes name's credentials to. An app
// that lists it under a container's secrets gets DATABASE_URL and libpq's
// PG* variables in its environment.
func SecretName(name string) string { return name + "-creds" }

// Database is what the page shows about one database.
type Database struct {
	Name string `json:"name"`
	// Postgres is the database's name in Postgres: <namespace>-<name>.
	Postgres  string    `json:"postgres"`
	Secret    string    `json:"secret"`
	Ready     bool      `json:"ready"`
	Protected bool      `json:"protected"`
	Created   time.Time `json:"created"`
}

// Manifest is the Database called name, as docs/postgres.md has it: in the
// community cluster, cloned from heap_template (pgvector and PostGIS), with
// DATABASE_URL and the PG* variables in its Secret. It has no namespace, so
// the same object goes in a sandbox or beside an app.yaml in heap-k8s.
// protected is deletionProtected: deleting a protected Database leaves the
// database and its data in Postgres.
func Manifest(name string, protected bool) *unstructured.Unstructured {
	cred := func(key, tmpl string) map[string]any {
		return map[string]any{"name": key, "secret": true, "template": tmpl}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kinda.rocks/v1beta1",
		"kind":       "Database",
		"metadata":   map[string]any{"name": name},
		"spec": map[string]any{
			"instance":          "community",
			"secretName":        SecretName(name),
			"deletionProtected": protected,
			"postgres":          map[string]any{"template": "heap_template"},
			"credentials": map[string]any{"templates": []any{
				cred("DATABASE_URL", "postgresql://{{ .Username }}:{{ .Password }}@{{ .Hostname }}:{{ .Port }}/{{ .Database }}"),
				cred("PGHOST", "{{ .Hostname }}"),
				cred("PGPORT", "{{ .Port }}"),
				cred("PGDATABASE", "{{ .Database }}"),
				cred("PGUSER", "{{ .Username }}"),
				cred("PGPASSWORD", "{{ .Password }}"),
			}},
		},
	}}
}

// ManifestYAML is [Manifest] as a file for heap-k8s.
func ManifestYAML(name string, protected bool) []byte {
	b, err := yaml.Marshal(Manifest(name, protected).Object)
	if err != nil {
		panic(err) // a map of strings, bools and slices always marshals
	}
	return append([]byte("# A Postgres database in Heap's shared cluster; see heap-k8s's docs/postgres.md.\n"), b...)
}

// Create makes the database name in ns.
func Create(ctx context.Context, c *kube.Client, ns, name string, protected bool) error {
	obj := Manifest(name, protected)
	obj.SetNamespace(ns)
	obj.SetAnnotations(map[string]string{"heap.recurse.com/made-by": "cheap"})
	_, err := c.Dynamic.Resource(Resource).Namespace(ns).Create(ctx, obj, metav1.CreateOptions{FieldManager: "cheap"})
	return err
}

// List returns the databases in ns, newest first.
func List(ctx context.Context, c *kube.Client, ns string) ([]Database, error) {
	l, err := c.Dynamic.Resource(Resource).Namespace(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]Database, 0, len(l.Items))
	for i := range l.Items {
		out = append(out, databaseFrom(&l.Items[i]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

// BySecret finds the database in ns whose credentials are in secret.
func BySecret(ctx context.Context, c *kube.Client, ns, secret string) (Database, bool, error) {
	all, err := List(ctx, c, ns)
	if err != nil {
		return Database{}, false, err
	}
	for _, d := range all {
		if d.Secret == secret {
			return d, true, nil
		}
	}
	return Database{}, false, nil
}

func databaseFrom(obj *unstructured.Unstructured) Database {
	d := Database{Name: obj.GetName(), Created: obj.GetCreationTimestamp().Time}
	d.Postgres, _, _ = unstructured.NestedString(obj.Object, "status", "database")
	d.Secret, _, _ = unstructured.NestedString(obj.Object, "spec", "secretName")
	d.Ready, _, _ = unstructured.NestedBool(obj.Object, "status", "status")
	d.Protected, _, _ = unstructured.NestedBool(obj.Object, "spec", "deletionProtected")
	return d
}

// SetProtected turns deletionProtected on or off.
func SetProtected(ctx context.Context, c *kube.Client, ns, name string, protected bool) error {
	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"deletionProtected": protected}})
	if err != nil {
		return err
	}
	_, err = c.Dynamic.Resource(Resource).Namespace(ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: "cheap"})
	return err
}

// Delete deletes the Database object. db-operator drops the database with
// it, unless it's protected, when the data stays in Postgres for an admin
// to drop.
func Delete(ctx context.Context, c *kube.Client, ns, name string) error {
	return c.Dynamic.Resource(Resource).Namespace(ns).Delete(ctx, name, metav1.DeleteOptions{})
}

// URL is the database's DATABASE_URL, password and all, read from its
// Secret with the person's own token.
func URL(ctx context.Context, c *kube.Client, ns, name string) (string, error) {
	s, err := c.Typed.CoreV1().Secrets(ns).Get(ctx, SecretName(name), metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	u, ok := s.Data["DATABASE_URL"]
	if !ok {
		return "", fmt.Errorf("%s has no DATABASE_URL yet", SecretName(name))
	}
	return string(u), nil
}

// Psql is how to reach the database with psql from a laptop: a postgres:18
// pod in ns that loads the database's Secret and sleeps for an hour, then
// psql through kubectl exec. The password never appears in the pod's spec,
// which everyone can read, and an exec session isn't the container's output,
// so nothing typed or printed lands in Loki. (heap-k8s's docs/postgres.md
// still runs psql as the pod's own process, which does.)
func Psql(ns, name string) string {
	return fmt.Sprintf(`kubectl -n %[1]s run psql --restart=Never --image=postgres:18 --overrides='
{"spec": {"containers": [{"name": "psql", "image": "postgres:18", "command": ["sleep", "3600"],
  "envFrom": [{"secretRef": {"name": %[2]q}}]}]}}'
kubectl -n %[1]s wait --for=condition=Ready pod/psql
kubectl -n %[1]s exec -it psql -- psql
kubectl -n %[1]s exec -i psql -- psql < schema.sql
kubectl -n %[1]s exec psql -- pg_dump --no-owner > backup.sql`, ns, SecretName(name))
}
