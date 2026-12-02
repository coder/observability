# Use a single bash shell for each job, and immediately exit on failure
SHELL := bash
.SHELLFLAGS = -ceu
.ONESHELL:

# This doesn't work on directories.
# See https://stackoverflow.com/questions/25752543/make-delete-on-error-for-directory-targets
.DELETE_ON_ERROR:

all: lint
.PHONY: all

lint: test/slo build lint/helm lint/rules readme
	./scripts/check-unstaged.sh
.PHONY: lint

lint/helm: lint/helm/coder-observability
.PHONY: lint/helm

lint/helm/coder-observability:
	helm lint --strict --set coder.image.tag=v$(shell ./scripts/version.sh) coder-observability/
.PHONY: lint/helm/coder-observability

# Generate the SLO dashboards from coder-observability/catalog.
gen/slo:
	go -C scripts/gen-slo-dashboards run . \
		-catalog $(CURDIR)/coder-observability/catalog \
		-out $(CURDIR)/coder-observability/templates/dashboards/slo
.PHONY: gen/slo

test/slo:
	go -C scripts/gen-slo-dashboards test ./...
.PHONY: test/slo

build: gen/slo
	./scripts/compile.sh
.PHONY: build

test/prometheus: build
	./scripts/test-prometheus.sh
.PHONY: test/prometheus

lint/rules: lint/helm/prometheus-rules
.PHONY: lint/rules

lint/helm/prometheus-rules:
	@./scripts/lint-rules.sh

.PHONY: lint/helm/prometheus-rules

# Set coder-observability/Chart.yaml version to the latest stable git tag.
# The release workflow runs this after a release and opens a pull request.
chart/version-sync:
	version=$(shell ./scripts/version.sh -s) && \
	if [ -z "$$version" ]; then \
		echo "No git tag found. Cannot set Chart.yaml version" >&2; \
		exit 1; \
	fi; \
	yq -i e ".version = \"$$version\"" coder-observability/Chart.yaml
.PHONY: chart/version-sync

# Usage: publish-patch, publish-minor, publish-major
# Starts a release of the head of main: dispatches the publish-helm workflow, which waits for a
# release manager other than you to approve it, then tags and publishes. See PUBLISH.md.
publish-%:
	git fetch origin main --tags --force && \
	version="$$(./scripts/version.sh --bump $*)" && \
	commit="$$(git rev-parse origin/main)" && \
	gh workflow run release.yaml --repo coder/observability --ref main -f version="$$version" -f commit="$$commit" && \
	echo "Started the release of $$version at $$commit. A release manager approves it in the Actions tab."

# Regenerate the README, including the install command version.
# The release workflow runs this after a release and opens a pull request.
readme: chart/version-sync
	go install github.com/norwoodj/helm-docs/cmd/helm-docs@latest
	helm-docs --output-file ../README.md \
		--values-file=values.yaml --chart-search-root=coder-observability --template-files=../README.gotmpl
