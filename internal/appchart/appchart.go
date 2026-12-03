// Package appchart is heap-k8s's charts/rc-app-template, the chart Argo CD
// renders every apps/<name>/app.yaml with. cHeap renders a sandbox app with
// the same chart, so the chart is the one judge of what an app.yaml may say,
// in the sandbox and in heap-k8s alike.
//
// heap-k8s is private and cHeap is public, so cHeap never carries a copy of
// the chart. It reads it at run time, from heap-k8s through the merge bot
// ([FromRepo]) or from a checkout on disk ([FromDir]).
package appchart

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/common/util"
	"helm.sh/helm/v4/pkg/chart/loader/archive"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"helm.sh/helm/v4/pkg/engine"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

// Path is where the chart is in heap-k8s.
const Path = "charts/rc-app-template"

// Chart is a loaded rc-app-template.
type Chart struct {
	chart *chart.Chart
}

// Load reads the chart from files, chart-relative path to contents. Its
// tests/ directory is left out.
func Load(files map[string][]byte) (*Chart, error) {
	var buffered []*archive.BufferedFile
	for name, data := range files {
		if strings.HasPrefix(name, "tests/") {
			continue
		}
		buffered = append(buffered, &archive.BufferedFile{Name: name, Data: data})
	}
	sort.Slice(buffered, func(i, j int) bool { return buffered[i].Name < buffered[j].Name })
	c, err := loader.LoadFiles(buffered)
	if err != nil {
		return nil, fmt.Errorf("loading %s: %w", Path, err)
	}
	return &Chart{chart: c}, nil
}

// Render renders appYAML as Argo CD would for a release named release in
// namespace ns. The release name is what the chart publishes the app at:
// <release>.k8s.cluster.recurse.com. An app.yaml the chart refuses, by its
// schema or one of its own checks, is an error that says why.
func (c *Chart) Render(appYAML []byte, release, ns string) ([]*unstructured.Unstructured, error) {
	var values map[string]any
	if err := yaml.Unmarshal(appYAML, &values); err != nil {
		return nil, fmt.Errorf("app.yaml: %w", err)
	}
	opts := common.ReleaseOptions{Name: release, Namespace: ns, Revision: 1, IsInstall: true}
	vals, err := util.ToRenderValuesWithSchemaValidation(c.chart, values, opts, common.DefaultCapabilities, false)
	if err != nil {
		return nil, err
	}
	rendered, err := engine.Render(c.chart, vals)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(rendered))
	for name := range rendered {
		names = append(names, name)
	}
	sort.Strings(names)
	var objs []*unstructured.Unstructured
	for _, name := range names {
		if path.Ext(name) != ".yaml" {
			continue
		}
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader([]byte(rendered[name])), 4096)
		for {
			var obj map[string]any
			err := dec.Decode(&obj)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			if len(obj) == 0 {
				continue
			}
			objs = append(objs, &unstructured.Unstructured{Object: obj})
		}
	}
	return objs, nil
}

// Source gives the current chart.
type Source interface {
	Chart(ctx context.Context) (*Chart, error)
}

// FromDir is the chart in a directory on disk, such as a heap-k8s checkout's
// charts/rc-app-template. It's read again on every call, so edits show at
// once.
type FromDir string

// Chart loads the chart from the directory.
func (d FromDir) Chart(context.Context) (*Chart, error) {
	files := map[string][]byte{}
	fsys := os.DirFS(string(d))
	err := fs.WalkDir(fsys, ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, p)
		files[p] = data
		return err
	})
	if err != nil {
		return nil, err
	}
	return Load(files)
}

// Repo reads a directory of heap-k8s; [github.Bot] is one. A directory's
// version is its git tree hash, which changes whenever anything in it does.
type Repo interface {
	DirVersion(ctx context.Context, path string) (string, error)
	Dir(ctx context.Context, path string) (version string, files map[string][]byte, err error)
}

// FromRepo is the chart in heap-k8s, read through repo. It asks repo at most
// once every Every whether the chart has changed, and reloads it only when it
// has.
type FromRepo struct {
	Repo  Repo
	Every time.Duration

	mu      sync.Mutex
	chart   *Chart
	version string
	checked time.Time
}

// Chart returns the chart as heap-k8s has it, at most Every old.
func (r *FromRepo) Chart(ctx context.Context) (*Chart, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.chart != nil && time.Since(r.checked) < r.Every {
		return r.chart, nil
	}
	version, err := r.Repo.DirVersion(ctx, Path)
	if err == nil && version == r.version && r.chart != nil {
		r.checked = time.Now()
		return r.chart, nil
	}
	var files map[string][]byte
	if err == nil {
		version, files, err = r.Repo.Dir(ctx, Path)
	}
	if err != nil {
		if r.chart != nil {
			return r.chart, nil // heap-k8s unreachable: the last chart will do
		}
		return nil, fmt.Errorf("reading %s from heap-k8s: %w", Path, err)
	}
	r.checked = time.Now()
	c, err := Load(files)
	if err != nil {
		return nil, err
	}
	r.chart, r.version = c, version
	return c, nil
}
