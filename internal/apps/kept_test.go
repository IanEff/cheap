package apps_test

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/IanEff/cheap/internal/apps"
	"github.com/IanEff/cheap/internal/login"
)

var (
	ian         = login.User{RCID: "7776", Name: "Ian"}
	pinnedImage = "docker.io/nginxinc/nginx-unprivileged:1.27-alpine"
	hosts       = []string{"argocd", "cheap"}
)

func TestProblem_IsEmptyForAValidNameAndAPinnedImage(t *testing.T) {
	t.Parallel()
	if why := apps.Problem(apps.App{Name: "hello", Image: pinnedImage}, hosts); why != "" {
		t.Fatalf("want no problem, got %q", why)
	}
}

func TestProblem_ExplainsWhatTheChartWouldRefuse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		app  apps.App
		want string
	}{
		{"a name starting with a digit", apps.App{Name: "1hello", Image: pinnedImage}, "can't be an app's name"},
		{"a name longer than 32", apps.App{Name: strings.Repeat("a", 33), Image: pinnedImage}, "can't be an app's name"},
		{"a platform host", apps.App{Name: "cheap", Image: pinnedImage}, "belongs to the platform"},
		{"an image with no registry", apps.App{Name: "hello", Image: "nginx:1.27"}, "has a part missing"},
		{"an image with no tag", apps.App{Name: "hello", Image: "docker.io/library/nginx"}, "has a part missing"},
		{"the latest tag", apps.App{Name: "hello", Image: "docker.io/library/nginx:latest"}, ":latest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if why := apps.Problem(tc.app, hosts); !strings.Contains(why, tc.want) {
				t.Errorf("want a problem saying %q, got %q", tc.want, why)
			}
		})
	}
}

func TestKeptAppYAML_NamesTheOwnerAndPublishesAPublicAppOnPort8080ByDefault(t *testing.T) {
	t.Parallel()
	want := `# Kept from cHeap by rc:7776 (Ian), from u-7776/hello.
# The other fields, and their defaults, are in apps/_template/app.yaml.
owners:
  - "rc:7776"
containers:
  hello:
    image: "docker.io/nginxinc/nginx-unprivileged:1.27-alpine"
    ports:
      http: 8080
    access: rc_public_url
`
	got := string(apps.KeptAppYAML(ian, apps.App{Name: "hello", Image: pinnedImage, Public: true}))
	if diff := cmp.Diff(want, got); diff != "" {
		t.Error(diff)
	}
}

func TestKeptAppYAML_KeepsAPrivateAppsPortAndGivesItNoAccess(t *testing.T) {
	t.Parallel()
	got := string(apps.KeptAppYAML(ian, apps.App{Name: "worker", Image: "ghcr.io/x/y:1", Port: 9000}))
	if strings.Contains(got, "access") {
		t.Errorf("want no access line, got:\n%s", got)
	}
	if !strings.Contains(got, "http: 9000") {
		t.Errorf("want port 9000, got:\n%s", got)
	}
}
