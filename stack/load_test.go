// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package stack_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	spec "github.com/blairham/stack-spec/stack"

	"github.com/blairham/k8s-rigging/identity"
	"github.com/blairham/k8s-rigging/stack"
)

func TestLoadFull(t *testing.T) {
	s, err := stack.Load(t.Context(), stack.LoadOptions{Root: os.DirFS("testdata/full")})
	if err != nil {
		t.Fatal(err)
	}
	if s.Isolation != stack.IsolationDedicated {
		t.Errorf("Isolation = %q", s.Isolation)
	}
	if got := *s.Model.Services["web"].Replicas; got != 2 {
		t.Errorf("stack.local.yaml was not merged: web replicas = %d", got)
	}

	wantSecrets := map[string]stack.SecretSource{
		"db-password": {Generate: &stack.Generate{Length: 24}},
		"web-tls": {TLS: &stack.TLS{
			Hosts: []string{"web.example.dev", "*.web.example.dev"}, Validity: 720 * time.Hour,
		}},
		"api-token": {Env: "API_TOKEN"},
	}
	if !reflect.DeepEqual(s.Secrets, wantSecrets) {
		t.Errorf("Secrets = %#v", s.Secrets)
	}

	db := s.Services["db"]
	if db.Kind != stack.StatefulSet || db.Storage == nil || db.Storage.Size.String() != "5Gi" ||
		db.Storage.Class != "standard" {
		t.Errorf("db = %+v (storage %+v)", db, db.Storage)
	}
	migrate := s.Services["migrate"]
	if migrate.Kind != stack.Job || migrate.Job == nil || *migrate.Job.BackoffLimit != 2 ||
		migrate.Job.ActiveDeadline != 10*time.Minute {
		t.Errorf("migrate = %+v (job %+v)", migrate, migrate.Job)
	}
	api := s.Services["api"]
	wantAPI := stack.Service{
		Kind:           stack.Deployment,
		NodeGroup:      "general",
		PodLabels:      map[string]string{"team": "storefront"},
		PodAnnotations: map[string]string{"example.dev/scrape": "true"},
		Expose:         []stack.Expose{{Port: "http", Host: "web.example.dev", Path: "/api"}},
	}
	if !reflect.DeepEqual(api, wantAPI) {
		t.Errorf("api = %#v", api)
	}
	web := s.Services["web"]
	if web.Kind != stack.Deployment || web.Expose[0].Path != "/" {
		t.Errorf("web = %+v: want a Deployment exposed at /", web)
	}
}

// TestEveryServiceHasSettings: a service without a kubernetes block still
// gets an entry, with the defaults.
func TestEveryServiceHasSettings(t *testing.T) {
	s := load(t, "services:\n  web:\n    image: nginx\n")
	if got := s.Services["web"]; got.Kind != stack.Deployment {
		t.Fatalf("web = %+v", got)
	}
	if s.Isolation != stack.IsolationShared {
		t.Errorf("Isolation = %q", s.Isolation)
	}
}

func load(t *testing.T, doc string) *stack.Stack {
	t.Helper()
	s, err := stack.Load(t.Context(), stack.LoadOptions{Root: fstest.MapFS{"stack.yaml": {Data: []byte(doc)}}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// problems loads doc and returns every problem as "line:col path: message",
// or "path: message" when unlocated.
func problems(t *testing.T, doc string, id identity.Identity) []string {
	t.Helper()
	_, err := stack.Load(t.Context(), stack.LoadOptions{
		Root: fstest.MapFS{"stack.yaml": {Data: []byte(doc)}}, Identity: id,
	})
	var ve *spec.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("got %v, want a *spec.ValidationError", err)
	}
	out := make([]string, 0, len(ve.Problems))
	for _, p := range ve.Problems {
		out = append(out, strings.TrimPrefix(p.String(), "stack.yaml:"))
	}
	return out
}

func TestProblems(t *testing.T) {
	tests := []struct {
		name string
		doc  string
		want []string
	}{
		{
			name: "unknown key, located",
			doc:  "services:\n  web:\n    image: nginx\n    kubernetes:\n      replica: 2\n",
			want: []string{`5:7: services.web.kubernetes.replica: unknown field "replica"`},
		},
		{
			name: "other engine's block is refused",
			doc:  "services:\n  web:\n    image: nginx\n    compose:\n      restart: always\n",
			want: []string{"5:7: services.web.compose: k8s-rigging does not honor the compose block"},
		},
		{
			name: "model and block problems together",
			doc:  "services:\n  web:\n    kubernetes:\n      kind: Pod\n",
			want: []string{
				"2:3: services.web: needs an image or a build",
				`4:13: services.web.kubernetes.kind: "Pod" is not a workload kind: use Deployment, StatefulSet or Job`,
			},
		},
		{
			name: "isolation",
			doc:  "kubernetes:\n  isolation: total\nservices:\n  web: {image: nginx}\n",
			want: []string{`2:14: kubernetes.isolation: "total" is not an isolation level: use "shared" or "dedicated"`},
		},
		{
			name: "secret sources",
			doc: "kubernetes:\n  secrets:\n    a: {generate: {length: 8}}\n    b: {env: 1BAD}\n" +
				"    c: {}\n    d: {tls: {hosts: [\"bad host\"], validity: 1m}}\n    e: {env: X, generate: {}}\n" +
				"services:\n  web: {image: nginx}\n",
			want: []string{
				"2:3: kubernetes.secrets.c: set exactly one of generate, tls and env",
				"3:28: kubernetes.secrets.a.generate.length: must be between 16 and 4096",
				`4:14: kubernetes.secrets.b.env: "1BAD" is not a valid environment variable name`,
				`6:23: kubernetes.secrets.d.tls.hosts[0]: "bad host" is not a DNS name`,
				"6:46: kubernetes.secrets.d.tls.validity: must be at least one hour",
				"7:14: kubernetes.secrets.e: set exactly one of generate, tls and env",
			},
		},
		{
			name: "secret references",
			doc: "kubernetes:\n  secrets:\n    cert: {tls: {hosts: [a.example.dev]}}\n    pw: {generate: {}}\n" +
				"services:\n  web:\n    image: nginx\n    secrets:\n      CERT: {ref: cert}\n      PW: {ref: pw, key: password}\n",
			want: []string{
				`services.web.secrets.CERT: secret "cert" holds ca.crt, tls.crt, tls.key: choose one with key`,
				`services.web.secrets.PW.key: secret "pw" holds value, not "password"`,
			},
		},
		{
			name: "jobs",
			doc: "services:\n  migrate:\n    image: m\n    replicas: 3\n    ports: [80]\n    readiness: {tcp: {port: \"80\"}}\n" +
				"    kubernetes:\n      kind: Job\n      expose: [{port: \"80\", host: m.example.dev}]\n      job: {backoffLimit: -1}\n" +
				"  web:\n    image: w\n    dependsOn: {migrate: {condition: ready}, api: {condition: completed}}\n" +
				"    kubernetes: {job: {}}\n  api: {image: a}\n",
			want: []string{
				`services.web.dependsOn.api: only a Job completes, and "api" is a Deployment`,
				`services.web.dependsOn.migrate: "migrate" is a Job, which is never ready: wait for it with "completed"`,
				`8:13: services.migrate.kubernetes.kind: a Job has no readiness: wait for it with the "completed" condition`,
				"8:13: services.migrate.kubernetes.kind: a Job runs once: replicas must be 1 or unset",
				"9:23: services.migrate.kubernetes.expose: a Job cannot be exposed",
				"10:27: services.migrate.kubernetes.job.backoffLimit: must be between 0 and 100",
				"14:17: services.web.kubernetes.job: job settings need kind: Job",
			},
		},
		{
			name: "strategy",
			doc: "services:\n  a:\n    image: a\n    kubernetes: {strategy: Replace}\n" +
				"  b:\n    image: b\n    kubernetes: {kind: StatefulSet, strategy: Recreate}\n" +
				"  c:\n    image: c\n    kubernetes: {strategy: RollingUpdate}\n",
			want: []string{
				`4:28: services.a.kubernetes.strategy: "Replace" is not a strategy: use RollingUpdate or Recreate`,
				"7:47: services.b.kubernetes.strategy: only a Deployment has a strategy, and this service is a StatefulSet",
			},
		},
		{
			name: "job ttl",
			doc: "services:\n  a:\n    image: a\n    kubernetes: {kind: Job, job: {ttlAfterFinished: 10s}}\n" +
				"  b:\n    image: b\n    kubernetes: {kind: Job, job: {ttlAfterFinished: 90.5s}}\n" +
				"  c:\n    image: c\n    kubernetes: {kind: Job, job: {ttlAfterFinished: soon}}\n" +
				"  d:\n    image: d\n    kubernetes: {kind: Job, job: {ttlAfterFinished: 1m}}\n",
			want: []string{
				`4:53: services.a.kubernetes.job.ttlAfterFinished: must be a whole number of seconds, at least 1m0s, such as "10m"`,
				`7:53: services.b.kubernetes.job.ttlAfterFinished: must be a whole number of seconds, at least 1m0s, such as "10m"`,
				`10:53: services.c.kubernetes.job.ttlAfterFinished: must be a whole number of seconds, at least 1m0s, such as "10m"`,
			},
		},
		{
			name: "fs group",
			doc: "services:\n  a:\n    image: a\n    kubernetes: {fsGroup: -1}\n" +
				"  b:\n    image: b\n    kubernetes: {fsGroup: 4294967296}\n" +
				"  c:\n    image: c\n    kubernetes: {fsGroup: 2000}\n",
			want: []string{
				"4:27: services.a.kubernetes.fsGroup: must be a group ID between 0 and 2147483647",
				"7:27: services.b.kubernetes.fsGroup: must be a group ID between 0 and 2147483647",
			},
		},
		{
			name: "files",
			doc: "services:\n  a:\n    image: a\n" +
				"    volumes: [{type: volume, source: files, target: /data}]\n" +
				"    secrets: {CERT: {ref: c, file: /etc/c.pem}}\n" +
				"    kubernetes:\n      files:\n" +
				"        - {path: etc/rel.conf}\n" +
				"        - {path: /etc/../x.conf}\n" +
				"        - {path: /data}\n" +
				"        - {path: /etc/c.pem}\n" +
				"        - {path: /etc/ok.conf, mode: 01000}\n" +
				"        - {path: /etc/ok.conf}\n" +
				"        - {path: /etc_ok.conf}\n" +
				"        - {path: \"/etc/sp ace\"}\n" +
				"        - {content: x}\n",
			want: []string{
				`services.a.volumes[0].source: "files" names the volume that holds the service's files: choose another name`,
				"7:7: services.a.kubernetes.files[8].path: a path is required",
				`8:18: services.a.kubernetes.files[0].path: "etc/rel.conf" must be a clean absolute path to a file`,
				`9:18: services.a.kubernetes.files[1].path: "/etc/../x.conf" must be a clean absolute path to a file`,
				`10:18: services.a.kubernetes.files[2].path: a volume is already mounted at "/data"`,
				`11:18: services.a.kubernetes.files[3].path: a secret file is already mounted at "/etc/c.pem"`,
				"12:38: services.a.kubernetes.files[4].mode: must be permission bits between 0 and 0777",
				`13:18: services.a.kubernetes.files[5].path: a file is already mounted at "/etc/ok.conf"`,
				`14:18: services.a.kubernetes.files[6].path: "/etc/ok.conf" and "/etc_ok.conf" cannot both be written: their names in the cluster collide`,
				`15:18: services.a.kubernetes.files[7].path: "/etc/sp ace" cannot be written: use only letters, digits, '-', '_', '.' and '/'`,
			},
		},
		{
			name: "init and sidecar containers",
			doc: "services:\n  web:\n    image: w\n    kubernetes:\n" +
				"      init:\n        - {image: x}\n        - {name: Bad_Name}\n        - {name: web}\n" +
				"        - {name: setup, image: \"\"}\n" +
				"      sidecars:\n        - {name: setup}\n" +
				"        - {name: proxy, environment: {1BAD: x, URL: \"${rigging:nope}\"}}\n" +
				"  once:\n    image: o\n    kubernetes:\n      kind: Job\n      sidecars: [{name: log}]\n",
			want: []string{
				"5:7: services.web.kubernetes.init[0].name: a name is required",
				`7:18: services.web.kubernetes.init[1].name: "Bad_Name" is not a valid container name`,
				`8:18: services.web.kubernetes.init[2].name: the pod already has a container named "web"`,
				`9:32: services.web.kubernetes.init[3].image: an image must not be empty: leave it out to run the service's image`,
				`11:18: services.web.kubernetes.sidecars[0].name: the pod already has a container named "setup"`,
				`12:45: services.web.kubernetes.sidecars[1].environment.1BAD: "1BAD" is not a valid environment variable name`,
				`12:53: services.web.kubernetes.sidecars[1].environment.URL: unknown token "${rigging:nope}"; ` +
					"the tokens are ${rigging:environment}, ${rigging:namespace}, ${rigging:owner}",
				"17:25: services.once.kubernetes.sidecars: a Job cannot have sidecars: a sidecar never exits, so the Job would never complete",
			},
		},
		{
			name: "sidecar ports, readiness and resources",
			doc: "services:\n  web:\n    image: w\n    ports: [{name: http, container: 8080}]\n    kubernetes:\n" +
				"      init:\n        - {name: setup, ports: [{container: 1}], readiness: {exec: [true]}}\n" +
				"      sidecars:\n" +
				"        - {name: a, ports: [{container: 9001}, {name: http, container: 9000}, {container: 0}, {name: web, container: 8080}]}\n" +
				"        - {name: proxy, ports: [{container: 8080}, {container: 9001}]}\n" +
				"        - {name: b, readiness: {http: {port: nope, path: x}, interval: soon}}\n" +
				"        - {name: c, resources: {cpuRequest: 2, cpuLimit: 1, memoryLimit: lots}}\n",
			want: []string{
				"7:18: services.web.kubernetes.init[0].readiness: an init container runs to completion: it has no readiness",
				"7:45: services.web.kubernetes.init[0].ports: an init container runs to completion: it has no ports",
				`9:55: services.web.kubernetes.sidecars[0].ports[1].name: the pod already has a port named "http"`,
				"9:91: services.web.kubernetes.sidecars[0].ports[2].container: a port between 1 and 65535 is required",
				`9:102: services.web.kubernetes.sidecars[0].ports[3].name: port 8080 is the service's port "http": give it that name or none`,
				"10:64: services.web.kubernetes.sidecars[1].ports[1].container: another sidecar already listens on port 9001",
				`11:18: services.web.kubernetes.sidecars[2].readiness.http.path: must start with /`,
				`11:18: services.web.kubernetes.sidecars[2].readiness.http.port: no port named "nope" in this service`,
				`11:72: services.web.kubernetes.sidecars[2].readiness.interval: "soon" is not a duration such as "5s"`,
				"12:18: services.web.kubernetes.sidecars[3].resources.cpuRequest: request 2 is above limit 1",
				`12:18: services.web.kubernetes.sidecars[3].resources.memoryLimit: "lots" is not a quantity such as "250m", "2" or "512Mi"`,
			},
		},
		{
			name: "container files share the pod's paths",
			doc: "services:\n  web:\n    image: w\n    kubernetes:\n" +
				"      files: [{path: /etc/web.conf, content: a}]\n" +
				"      init:\n        - {name: setup, files: [{path: /etc/web.conf, content: b}]}\n" +
				"      sidecars:\n        - {name: proxy, files: [{path: /etc/proxy.conf, content: c}]}\n" +
				"        - {name: agent, files: [{path: /etc/proxy.conf, content: d}, {path: rel, content: e}]}\n",
			want: []string{
				`7:40: services.web.kubernetes.init[0].files[0].path: a file is already mounted at "/etc/web.conf"`,
				`10:40: services.web.kubernetes.sidecars[1].files[0].path: a file is already mounted at "/etc/proxy.conf"`,
				`10:77: services.web.kubernetes.sidecars[1].files[1].path: "rel" must be a clean absolute path to a file`,
			},
		},
		{
			name: "container name and the Service",
			doc: "services:\n  web:\n    image: w\n    kubernetes: {containerName: App, annotations: {rigging.io/x: y}}\n" +
				"  db:\n    image: d\n    kubernetes: {kind: StatefulSet, headless: false, publishNotReady: true}\n" +
				"  api:\n    image: a\n    kubernetes:\n      containerName: app\n      sidecars: [{name: app}]\n",
			want: []string{
				`4:33: services.web.kubernetes.containerName: "App" is not a valid container name`,
				`4:66: services.web.kubernetes.annotations.rigging.io/x: "rigging.io/x" is reserved for k8s-rigging's own use`,
				"7:47: services.db.kubernetes.headless: a StatefulSet's Service is always headless and routes to pods before they are ready",
				`12:25: services.api.kubernetes.sidecars[0].name: the pod already has a container named "app"`,
			},
		},
		{
			name: "service namespace",
			doc: "services:\n  web:\n    image: w\n    kubernetes: {namespace: Web}\n" +
				"  api:\n    image: a\n    kubernetes: {namespace: kube-system}\n",
			want: []string{
				`4:29: services.web.kubernetes.namespace: "Web" is not a valid namespace name`,
				`7:29: services.api.kubernetes.namespace: "kube-system" is one of the cluster's own namespaces`,
			},
		},
		{
			name: "shared claim",
			doc:  "services:\n  web:\n    image: w\n    replicas: 3\n    volumes: [{type: volume, source: data, target: /d}]\n",
			want: []string{"services.web.replicas: 3 replicas would share one ReadWriteOnce volume: " +
				"use kubernetes.kind: StatefulSet, which gives each replica its own"},
		},
		{
			name: "ephemeral storage",
			doc: "services:\n  web:\n    image: w\n    kubernetes: {ephemeralStorage: {request: 2Gi, limit: 1Gi}}\n" +
				"  api:\n    image: a\n    kubernetes: {ephemeralStorage: {limit: lots}}\n",
			want: []string{
				"4:46: services.web.kubernetes.ephemeralStorage.request: is more than the limit",
				`7:44: services.api.kubernetes.ephemeralStorage.limit: "lots" is not a positive quantity`,
			},
		},
		{
			name: "leases",
			doc: "services:\n  web:\n    image: w\n    kubernetes: {leases: {hold: [Bad_Name, a, a], namespace: kube-x}}\n" +
				"  default:\n    image: d\n    kubernetes: {leases: {read: true}}\n",
			want: []string{
				`4:34: services.web.kubernetes.leases.hold[0]: "Bad_Name" is not a valid Lease name`,
				`4:47: services.web.kubernetes.leases.hold[2]: the Lease "a" is already listed`,
				`4:62: services.web.kubernetes.leases.namespace: "kube-x" is one of the cluster's own namespaces`,
				"7:33: services.default.kubernetes.leases: a service named default cannot be granted Leases: its ServiceAccount would be the one every pod in the namespace runs as",
			},
		},
		{
			name: "pod fields",
			doc: "services:\n  web:\n    image: w\n    environment: {A: a}\n    kubernetes:\n" +
				"      podFields: {A: metadata.name, b-c: metadata.name, POD: spec.containers, ID: metadata.uid}\n" +
				"      sidecars:\n        - {name: proxy, environment: {ID: x}}\n",
			want: []string{
				`6:22: services.web.kubernetes.podFields.A: "A" is set in the service's environment too: set it in one place`,
				`6:42: services.web.kubernetes.podFields.b-c: "b-c" is not a valid environment variable name`,
				`6:62: services.web.kubernetes.podFields.POD: "spec.containers" is not a pod field: use one of metadata.name, metadata.namespace, metadata.uid, spec.nodeName, spec.serviceAccountName, status.podIP, status.hostIP`,
				`8:43: services.web.kubernetes.sidecars[0].environment.ID: "ID" is set from the pod's fields: it cannot also be set here`,
			},
		},
		{
			name: "storage",
			doc: "services:\n  a:\n    image: a\n    volumes: [{type: volume, target: /scratch}]\n    kubernetes: {storage: {size: 1Gi}}\n" +
				"  b:\n    image: b\n    volumes: [{type: volume, source: d, target: /d}]\n    kubernetes: {storage: {size: lots, class: Fast}}\n" +
				"  c:\n    image: c\n    volumes: [{type: volume, source: d, target: /d}]\n    kubernetes: {storage: {size: \"0\"}}\n" +
				"  d:\n    image: d\n    volumes: [{type: volume, source: d, target: /d}]\n    kubernetes: {storage: {class: fast}}\n",
			want: []string{
				"5:34: services.a.kubernetes.storage: the service has no named volume to size",
				`9:34: services.b.kubernetes.storage.size: "lots" is not a quantity such as "5Gi"`,
				`9:47: services.b.kubernetes.storage.class: "Fast" is not a valid StorageClass name`,
				"13:34: services.c.kubernetes.storage.size: must be more than zero",
				`17:17: services.d.kubernetes.storage.size: a size is required, such as "5Gi"`,
			},
		},
		{
			name: "expose",
			doc: "services:\n  a:\n    image: a\n    ports: [{container: 80, name: http}]\n" +
				"    kubernetes:\n      expose:\n        - {port: grpc, host: a.example.dev, path: api}\n        - {port: \"80\", host: x.example.dev}\n" +
				"  b:\n    image: b\n    ports: [80]\n    kubernetes:\n      expose: [{port: \"80\", host: x.example.dev}, {host: Bad_Host}]\n",
			want: []string{
				`7:18: services.a.kubernetes.expose[0].port: "grpc" is not one of the service's ports`,
				`7:51: services.a.kubernetes.expose[0].path: "api" must be a URL path starting with '/'`,
				`13:7: services.b.kubernetes.expose[0]: x.example.dev/ is already exposed by "a"`,
				"13:7: services.b.kubernetes.expose[1].port: a port is required",
				`13:58: services.b.kubernetes.expose[1].host: "Bad_Host" is not a DNS name`,
			},
		},
		{
			name: "pod metadata and reserved keys",
			doc: "services:\n  web:\n    image: w\n    kubernetes:\n" +
				"      podLabels: {rigging.io/service: x, app.kubernetes.io/managed-by: y, ok: \"bad value!\", \"-bad\": v}\n" +
				"      podAnnotations: {sub.rigging.io/x: y, example.dev/fine: z}\n      nodeGroup: GPU\n",
			want: []string{
				`5:39: services.web.kubernetes.podLabels.rigging.io/service: "rigging.io/service" is reserved for k8s-rigging's own use`,
				`5:72: services.web.kubernetes.podLabels.app.kubernetes.io/managed-by: "app.kubernetes.io/managed-by" is reserved for k8s-rigging's own use`,
				`5:79: services.web.kubernetes.podLabels.ok: "bad value!" is not a valid label value: ` +
					`a valid label must be an empty string or consist of alphanumeric characters, '-', '_' or '.', ` +
					`and must start and end with an alphanumeric character (e.g. 'MyValue',  or 'my_value',  or '12345', ` +
					`regex used for validation is '(([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9])?')`,
				`5:101: services.web.kubernetes.podLabels.-bad: "-bad" is not a valid key: name part must consist of ` +
					`alphanumeric characters, '-', '_' or '.', and must start and end with an alphanumeric character ` +
					`(e.g. 'MyName',  or 'my.name',  or '123-abc', regex used for validation is ` +
					`'([A-Za-z0-9][-A-Za-z0-9_.]*)?[A-Za-z0-9]')`,
				`6:42: services.web.kubernetes.podAnnotations.sub.rigging.io/x: "sub.rigging.io/x" is reserved for k8s-rigging's own use`,
				`7:18: services.web.kubernetes.nodeGroup: "GPU" is not a valid node group name`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := problems(t, tt.doc, identity.Identity{})
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}

// TestModelFields: the model's files, init steps, sidecars and fsGroup
// become the service's settings exactly as the kubernetes block's did, the
// block's forms still work with a warning, and setting one in both places
// is an error.
func TestModelFields(t *testing.T) {
	load := func(t *testing.T, doc string) (*stack.Stack, error) {
		t.Helper()
		return stack.Load(t.Context(), stack.LoadOptions{Root: fstest.MapFS{"stack.yaml": {Data: []byte(doc)}}})
	}
	model := "services:\n  web:\n    image: w\n    ports: [{container: 80}]\n" +
		"    fsGroup: 2000\n    files: [{path: /etc/w.conf, content: x, mode: 0600}]\n" +
		"    init: [{name: migrate, command: echo hi}]\n" +
		"    sidecars: [{name: proxy, image: p, ports: [{name: proxy, container: 8080}]}]\n" +
		"    kubernetes: {sharedStorage: [proxy]}\n"
	s, err := load(t, model)
	if err != nil {
		t.Fatal(err)
	}
	web := s.Services["web"]
	if web.FSGroup == nil || *web.FSGroup != 2000 {
		t.Errorf("FSGroup = %v", web.FSGroup)
	}
	if len(web.Files) != 1 || web.Files[0].Path != "/etc/w.conf" || web.Files[0].Mode == nil ||
		*web.Files[0].Mode != 0o600 {
		t.Errorf("Files = %+v", web.Files)
	}
	if len(web.Init) != 1 || !reflect.DeepEqual(web.Init[0].Command, []string{"/bin/sh", "-c", "echo hi"}) {
		t.Errorf("Init = %+v", web.Init)
	}
	if len(web.Sidecars) != 1 || !web.Sidecars[0].SharedStorage || web.Sidecars[0].Ports[0].Container != 8080 {
		t.Errorf("Sidecars = %+v", web.Sidecars)
	}
	if len(s.Warnings) != 0 {
		t.Errorf("Warnings = %v", s.Warnings)
	}

	block := "services:\n  web:\n    image: w\n    kubernetes:\n      fsGroup: 2000\n" +
		"      files: [{path: /etc/w.conf, content: x}]\n      sidecars: [{name: proxy, image: p}]\n"
	s, err = load(t, block)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(s.Warnings))
	for _, w := range s.Warnings {
		got = append(got, w.Path+": "+w.Message)
	}
	want := []string{
		"services.web.kubernetes.files: is deprecated and will be removed in the next release: move it to services.web.files",
		"services.web.kubernetes.fsGroup: is deprecated and will be removed in the next release: move it to services.web.fsGroup",
		"services.web.kubernetes.sidecars: is deprecated and will be removed in the next release: move it to services.web.sidecars",
	}
	slices.Sort(got)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("warnings:\n%s", strings.Join(got, "\n"))
	}
	if web := s.Services["web"]; web.FSGroup == nil || len(web.Files) != 1 || len(web.Sidecars) != 1 {
		t.Errorf("the block's forms were not honored: %+v", web)
	}

	both := problems(
		t,
		"services:\n  web:\n    image: w\n    fsGroup: 1\n    kubernetes:\n      fsGroup: 2\n",
		identity.Identity{},
	)
	if want := []string{
		"6:7: services.web.kubernetes.fsGroup: is set both here and as services.web.fsGroup: keep only services.web.fsGroup",
	}; !reflect.DeepEqual(
		both,
		want,
	) {
		t.Errorf("both: %q", both)
	}
}

func TestModelFieldProblems(t *testing.T) {
	tests := []struct {
		name string
		doc  string
		want []string
	}{
		{
			name: "a Job's model sidecars",
			doc:  "services:\n  m:\n    image: m\n    sidecars: [{name: s}]\n    kubernetes: {kind: Job}\n",
			want: []string{
				"services.m.sidecars: a Job cannot have sidecars: a sidecar never exits, so the Job would never complete",
			},
		},
		{
			name: "a model file the cluster cannot name",
			doc:  "services:\n  web:\n    image: w\n    files: [{path: '/etc/a b', content: x}]\n",
			want: []string{
				`services.web.files[0].path: "/etc/a b" cannot be written: use only letters, digits, '-', '_', '.' and '/'`,
			},
		},
		{
			name: "sharedStorage names no sidecar",
			doc:  "services:\n  web:\n    image: w\n    kubernetes: {sharedStorage: [nope]}\n",
			want: []string{`4:34: services.web.kubernetes.sharedStorage[0]: the service has no sidecar named "nope"`},
		},
		{
			name: "a sidecar's udp port",
			doc:  "services:\n  web:\n    image: w\n    sidecars: [{name: s, ports: [{container: 53, protocol: udp}]}]\n",
			want: []string{
				"services.web.sidecars[0].ports[0].protocol: a sidecar's port is published by the service's Service over TCP: udp is not supported",
			},
		},
		{
			name: "a model problem is reported once",
			doc:  "services:\n  web:\n    image: w\n    fsGroup: -1\n",
			want: []string{"4:5: services.web.fsGroup: cannot be negative"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := problems(t, tt.doc, identity.Identity{}); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}

// TestReservedFollowsIdentity: the reserved keys are the identity's, not a
// fixed domain.
func TestReservedFollowsIdentity(t *testing.T) {
	id := identity.Identity{Name: "acme", Domain: "example.dev"}
	doc := "services:\n  web:\n    image: w\n    kubernetes:\n      podLabels: {rigging.io/x: a, example.dev/y: b}\n"
	want := []string{
		`5:51: services.web.kubernetes.podLabels.example.dev/y: "example.dev/y" is reserved for k8s-rigging's own use`,
	}
	if got := problems(t, doc, id); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}

func TestFromModel(t *testing.T) {
	if _, err := stack.FromModel(nil, identity.Identity{}, nil); !errors.Is(err, stack.ErrNilModel) {
		t.Errorf("nil model: %v", err)
	}
	m := &spec.Stack{Services: map[string]spec.Service{"web": {Image: "nginx"}}}
	var idErr *identity.Error
	if _, err := stack.FromModel(m, identity.Identity{Name: "x"}, nil); !errors.As(err, &idErr) {
		t.Errorf("bad identity: %v", err)
	}
	s, err := stack.FromModel(m, identity.Identity{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Model != m || s.Services["web"].Kind != stack.Deployment {
		t.Errorf("FromModel = %+v", s)
	}
}

func TestLoadHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := stack.Load(ctx, stack.LoadOptions{Root: os.DirFS("testdata/full")})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func FuzzLoad(f *testing.F) {
	for _, name := range []string{"stack.yaml", "stack.local.yaml"} {
		data, err := os.ReadFile("testdata/full/" + name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Add([]byte("services:\n  a:\n    image: a\n    kubernetes: {kind: Job, job: {backoffLimit: 1}}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		s, err := stack.Load(t.Context(), stack.LoadOptions{Root: fstest.MapFS{"stack.yaml": {Data: data}}})
		if err == nil && len(s.Services) != len(s.Model.Services) {
			t.Fatalf("%d settings for %d services", len(s.Services), len(s.Model.Services))
		}
	})
}
