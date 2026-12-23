.PHONY: all build test test-envtest docs fmt vet tidy clean check

# The envtest tier runs a real kube-apiserver and etcd from these binaries.
ENVTEST_K8S_VERSION ?= 1.38.0
SETUP_ENVTEST ?= go run sigs.k8s.io/controller-runtime/tools/setup-envtest@v0.25.3

all: build

build:
	go build ./...

test:
	go test -race ./...

# test, with the envtest tier required rather than skipped. CI runs this.
test-envtest:
	KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) -p path)" RIGGING_REQUIRE_ENVTEST=1 go test -race ./...

# Regenerate docs/cli.md from the commands' own help.
docs:
	go test ./command -run TestCLIReferenceIsCurrent -update

fmt:
	go tool gofumpt -w . 2>/dev/null || gofmt -w .

vet:
	go vet ./...

tidy:
	go mod tidy

clean:
	go clean -testcache

check: vet test
