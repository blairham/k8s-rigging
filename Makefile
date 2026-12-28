.PHONY: all build test test-envtest docs fmt vet tidy clean check

# The envtest tier runs a real kube-apiserver and etcd from these binaries.
ENVTEST_K8S_VERSION ?= 1.38.0
SETUP_ENVTEST ?= go run sigs.k8s.io/controller-runtime/tools/setup-envtest@v0.25.3

# The repository holds two Go modules: the library and CLI, and
# plugins/k8s-rigging, the engine's plugin binary (published at
# stack/engine/k8s-rigging), which carries gRPC and plugin-registry so a
# consumer of the library never pulls them. Every target runs in each.
MODULES := . plugins/k8s-rigging

all: build

build:
	@for m in $(MODULES); do (cd $$m && go build ./...) || exit 1; done

test:
	@for m in $(MODULES); do (cd $$m && go test -race ./...) || exit 1; done

# test, with the envtest tier required rather than skipped. CI runs this.
test-envtest:
	@assets="$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) -p path)" && \
	for m in $(MODULES); do (cd $$m && KUBEBUILDER_ASSETS="$$assets" RIGGING_REQUIRE_ENVTEST=1 go test -race ./...) || exit 1; done

# Regenerate docs/cli.md from the commands' own help.
docs:
	go test ./command -run TestCLIReferenceIsCurrent -update

fmt:
	go tool gofumpt -w . 2>/dev/null || gofmt -w .

vet:
	@for m in $(MODULES); do (cd $$m && go vet ./...) || exit 1; done

tidy:
	@for m in $(MODULES); do (cd $$m && go mod tidy) || exit 1; done

clean:
	go clean -testcache

check: vet test
