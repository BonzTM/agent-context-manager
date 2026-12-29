# Project-specific values and targets for the Makefile.
APP := acm

# Every platform of .github/workflows/release.yml. The gate covers linux/amd64.
CROSS_TARGETS := linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64

.PHONY: cross-build $(addprefix cross-,$(CROSS_TARGETS))
cross-build: $(addprefix cross-,$(CROSS_TARGETS)) ## Vet and compile acm for every other release platform.

# vet also compiles the tests, so a test that cannot build on a platform fails here.
$(addprefix cross-,$(CROSS_TARGETS)): cross-%:
	GOOS=$(firstword $(subst /, ,$*)) GOARCH=$(lastword $(subst /, ,$*)) CGO_ENABLED=0 go vet ./...
	GOOS=$(firstword $(subst /, ,$*)) GOARCH=$(lastword $(subst /, ,$*)) CGO_ENABLED=0 go build -o /dev/null ./cmd/$(APP)
