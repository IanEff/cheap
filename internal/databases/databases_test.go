package databases_test

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml"

	"github.com/IanEff/cheap/internal/databases"
	"github.com/IanEff/cheap/internal/kube"
	"github.com/IanEff/cheap/internal/kube/kubefake"
)

func made(t *testing.T, typed ...runtime.Object) *kube.Client {
	t.Helper()
	c := kubefake.New(databases.Resources, nil, typed...)
	if err := databases.Create(t.Context(), c, "u-7776", "mydb", true); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestManifest_IsTheDatabaseDocsPostgresDescribes(t *testing.T) {
	t.Parallel()
	spec := databases.Manifest("mydb", true).Object["spec"].(map[string]any)
	for _, tc := range []struct {
		field string
		want  any
	}{
		{"instance", "community"},
		{"secretName", "mydb-creds"},
		{"deletionProtected", true},
		{"postgres", map[string]any{"template": "heap_template"}},
	} {
		if diff := cmp.Diff(tc.want, spec[tc.field]); diff != "" {
			t.Errorf("%s: %s", tc.field, diff)
		}
	}
	var keys []string
	for _, tmpl := range spec["credentials"].(map[string]any)["templates"].([]any) {
		keys = append(keys, tmpl.(map[string]any)["name"].(string))
	}
	if diff := cmp.Diff([]string{"DATABASE_URL", "PGHOST", "PGPORT", "PGDATABASE", "PGUSER", "PGPASSWORD"}, keys); diff != "" {
		t.Errorf("credentials: %s", diff)
	}
}

func TestManifestYAML_HasNoNamespaceSoItFitsBesideAnAppYAML(t *testing.T) {
	t.Parallel()
	var obj map[string]any
	if err := yaml.Unmarshal(databases.ManifestYAML("mydb", true), &obj); err != nil {
		t.Fatal(err)
	}
	if ns, ok := obj["metadata"].(map[string]any)["namespace"]; ok {
		t.Errorf("want no namespace, got %v", ns)
	}
}

func TestList_ShowsADatabaseAsMakingUntilDbOperatorSaysItExists(t *testing.T) {
	t.Parallel()
	c := made(t)
	list, err := databases.List(t.Context(), c, "u-7776")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Ready || !list[0].Protected || list[0].Secret != "mydb-creds" {
		t.Fatalf("want mydb, protected and not ready, got %+v", list)
	}
	obj, _ := c.Dynamic.Resource(databases.Resource).Namespace("u-7776").Get(t.Context(), "mydb", metav1.GetOptions{})
	_ = unstructured.SetNestedField(obj.Object, map[string]any{"status": true, "database": "u-7776-mydb"}, "status")
	_, _ = c.Dynamic.Resource(databases.Resource).Namespace("u-7776").Update(t.Context(), obj, metav1.UpdateOptions{})
	list, _ = databases.List(t.Context(), c, "u-7776")
	if !list[0].Ready || list[0].Postgres != "u-7776-mydb" {
		t.Errorf("want ready as u-7776-mydb, got %+v", list[0])
	}
}

func TestBySecret_FindsTheDatabaseAnAppsSecretBelongsTo(t *testing.T) {
	t.Parallel()
	c := made(t)
	db, ok, err := databases.BySecret(t.Context(), c, "u-7776", "mydb-creds")
	if err != nil || !ok || db.Name != "mydb" {
		t.Errorf("want mydb, got %+v, %v, %v", db, ok, err)
	}
	if _, ok, _ := databases.BySecret(t.Context(), c, "u-7776", "api-keys"); ok {
		t.Error("want no database for a Secret no database wrote")
	}
}

func TestSetProtected_TurnsDeletionProtectionOff(t *testing.T) {
	t.Parallel()
	c := made(t)
	if err := databases.SetProtected(t.Context(), c, "u-7776", "mydb", false); err != nil {
		t.Fatal(err)
	}
	if list, _ := databases.List(t.Context(), c, "u-7776"); list[0].Protected {
		t.Error("want mydb unprotected")
	}
}

func TestURL_ReadsDatabaseURLFromTheSecret(t *testing.T) {
	t.Parallel()
	const fakeURL = "postgresql://u:p@h:5432/d" //nolint:gosec // made up, in a fake Secret
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "mydb-creds", Namespace: "u-7776"},
		Data:       map[string][]byte{"DATABASE_URL": []byte(fakeURL)},
	}
	got, err := databases.URL(t.Context(), made(t, secret), "u-7776", "mydb")
	if err != nil || got != fakeURL {
		t.Errorf("want the URL, got %q, %v", got, err)
	}
}

func TestPsql_LoadsTheSecretAndRunsPsqlThroughExecSoNothingReachesLoki(t *testing.T) {
	t.Parallel()
	got := databases.Psql("u-7776", "mydb")
	for _, want := range []string{
		`"secretRef": {"name": "mydb-creds"}`,
		`"command": ["sleep", "3600"]`,
		"kubectl -n u-7776 exec -it psql -- psql",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in:\n%s", want, got)
		}
	}
}
