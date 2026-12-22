// Package appcharttest is a stand-in for heap-k8s's charts/rc-app-template,
// for tests. heap-k8s is private and cHeap is public, so this is written for
// cHeap's tests, not copied: it has the real chart's shape (one Deployment
// and Service per container, an HTTPRoute at <release>.k8s.cluster.recurse.com
// for rc_public_url, a quota for the namespace, a schema that requires
// owners and a pinned image) and nothing else.
package appcharttest

import "github.com/IanEff/cheap/internal/appchart"

// Files are the stand-in chart's files.
var Files = map[string]string{
	"Chart.yaml":  "apiVersion: v2\nname: rc-app-template\nversion: 0.1.0\n",
	"values.yaml": "containers: {}\n",
	"values.schema.json": `{
  "type": "object",
  "required": ["owners"],
  "properties": {
    "owners": {"type": "array", "minItems": 1, "items": {"type": "string"}},
    "containers": {
      "type": "object",
      "propertyNames": {"pattern": "^[a-z]([-a-z0-9]{0,30}[a-z0-9])?$"},
      "additionalProperties": {
        "type": "object",
        "required": ["image"],
        "properties": {
          "image": {"type": "string", "allOf": [{"pattern": "^[a-z0-9.-]+/[^:@]+:[A-Za-z0-9_.-]+$"}, {"not": {"pattern": ":latest$"}}]},
          "secrets": {"type": "array", "items": {"type": "string"}}
        }
      }
    }
  }
}`,
	"templates/deployment.yaml": `{{- range $name, $c := .Values.containers }}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ $name }}
spec:
  selector: {matchLabels: {app: {{ $name }}}}
  template:
    metadata: {labels: {app: {{ $name }}}}
    spec:
      containers:
        - name: {{ $name }}
          image: {{ $c.image }}
          {{- with $c.secrets }}
          envFrom:
            {{- range . }}
            - secretRef: {name: {{ . }}}
            {{- end }}
          {{- end }}
{{- end }}
`,
	"templates/service.yaml": `{{- range $name, $c := .Values.containers }}
{{- if $c.ports }}
---
apiVersion: v1
kind: Service
metadata:
  name: {{ $name }}
spec:
  selector: {app: {{ $name }}}
  ports:
    - {name: http, port: {{ $c.ports.http }}, targetPort: http}
{{- end }}
{{- end }}
`,
	"templates/httproute.yaml": `{{- range $name, $c := .Values.containers }}
{{- if eq ($c.access | default "") "rc_public_url" }}
{{- if has $.Release.Name (list "argocd" "cheap") }}
{{- fail (printf "%s.k8s.cluster.recurse.com belongs to the platform" $.Release.Name) }}
{{- end }}
---
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: {{ $name }}
spec:
  parentRefs:
    - {group: gateway.networking.k8s.io, kind: Gateway, namespace: gateway, name: heap, sectionName: https}
  hostnames:
    - {{ $.Release.Name }}.k8s.cluster.recurse.com
  rules:
    - backendRefs:
        - {name: {{ $name }}, port: {{ $c.ports.http }}}
{{- end }}
{{- end }}
`,
	"templates/resourcequota.yaml": `apiVersion: v1
kind: ResourceQuota
metadata:
  name: quota
spec:
  hard: {pods: "5"}
`,
}

// Chart is the stand-in chart, loaded.
func Chart() *appchart.Chart {
	files := map[string][]byte{}
	for name, data := range Files {
		files[name] = []byte(data)
	}
	c, err := appchart.Load(files)
	if err != nil {
		panic(err)
	}
	return c
}
