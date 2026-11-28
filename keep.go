package main

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Keep it turns a HeapApp in someone's sandbox into apps/<name>/app.yaml in
// heap-k8s, which charts/rc-app-template renders and Argo CD deploys as
// app-<name>. The checks below are the chart's own (values.schema.json and
// templates/ingress.yaml), made before the pull request instead of failing
// Argo CD's render after it merges.

var (
	// A container's name: values.schema.json, containers' propertyNames.
	// It is also the app's directory, namespace app-<name> and host.
	keepName = regexp.MustCompile(`^[a-z]([-a-z0-9]{0,30}[a-z0-9])?$`)
	// values.schema.json, a container's image: a registry, a name and a tag
	// or digest.
	keepImage = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]+)?/[^\s:@]+(:[A-Za-z0-9_.-]+|@sha256:[a-f0-9]{64})$`)
)

// keepCheck says why a sandbox app can't be kept as it is, or "".
func keepCheck(a app, platformHosts []string) string {
	switch {
	case !keepName.MatchString(a.Name):
		return fmt.Sprintf("%q can't be an app's name in heap-k8s: up to 32 lowercase letters, digits and dashes, starting with a letter.", a.Name)
	case slices.Contains(platformHosts, a.Name):
		return fmt.Sprintf("%s.k8s.cluster.recurse.com belongs to the platform. Relaunch it under another name to keep it.", a.Name)
	case !keepImage.MatchString(a.Image):
		return fmt.Sprintf("heap-k8s needs the image's registry and a tag or digest, like docker.io/nginxinc/nginx-unprivileged:1.27-alpine. %q has a part missing.", a.Image)
	case strings.HasSuffix(a.Image, ":latest"):
		return "heap-k8s refuses :latest, so that a restart never changes what runs. Pin a tag."
	}
	return ""
}

// appYAML is the app.yaml for a kept app: its owner, and its one container
// with the image, port and access it had in the sandbox. Everything else
// takes the chart's defaults, listed in apps/_template/app.yaml. Its inputs
// have passed keepCheck.
func appYAML(u user, a app) []byte {
	port := a.Port
	if port == 0 {
		port = 8080 // HeapApp's default
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Kept from cHeap by %s (%s), from %s/%s.\n", u.Username(), u.Name, u.Sandbox(), a.Name)
	b.WriteString("# The other fields, and their defaults, are in apps/_template/app.yaml.\n")
	b.WriteString("owners:\n")
	fmt.Fprintf(&b, "  - %s\n", strconv.Quote(u.Username()))
	b.WriteString("containers:\n")
	fmt.Fprintf(&b, "  %s:\n", a.Name)
	fmt.Fprintf(&b, "    image: %s\n", strconv.Quote(a.Image))
	b.WriteString("    ports:\n")
	fmt.Fprintf(&b, "      http: %d\n", port)
	if a.Public {
		b.WriteString("    access: rc_public_url\n")
	}
	return []byte(b.String())
}
