# Go is never installed on the host: $(GO) defaults to a wrapper that runs the
# official golang image. CI overrides it with GO=go.
GO ?= ./scripts/go
# Each server is tagged on its own line: drive/vX.Y.Z, email/vX.Y.Z and calendar/vX.Y.Z. The tag
# prefix is stripped, so tag drive/v0.2.0 builds as 0.2.0. Untagged builds fall back to the short sha.
VERSION_DRIVE ?= $(shell git describe --tags --match 'drive/v*' --always --dirty 2>/dev/null | sed 's|^drive/v||' | grep . || echo dev)
VERSION_EMAIL ?= $(shell git describe --tags --match 'email/v*' --always --dirty 2>/dev/null | sed 's|^email/v||' | grep . || echo dev)
VERSION_CALENDAR ?= $(shell git describe --tags --match 'calendar/v*' --always --dirty 2>/dev/null | sed 's|^calendar/v||' | grep . || echo dev)
VERSION_GATEWAY ?= $(shell git describe --tags --match 'gateway/v*' --always --dirty 2>/dev/null | sed 's|^gateway/v||' | grep . || echo dev)
# Shared tools (the moose CLI, relay proxy) ride the drive version line.
VERSION ?= $(VERSION_DRIVE)
LDFLAGS := -s -w -X main.version=$(VERSION)
LDFLAGS_DRIVE := -s -w -X main.version=$(VERSION_DRIVE)
LDFLAGS_EMAIL := -s -w -X main.version=$(VERSION_EMAIL)
LDFLAGS_CALENDAR := -s -w -X main.version=$(VERSION_CALENDAR)
LDFLAGS_GATEWAY := -s -w -X main.version=$(VERSION_GATEWAY)
# Server binaries get their own version; everything else under cmd/ uses LDFLAGS.
SERVER_CMDS := moose-drive moose-drive-lambda moose-email moose-email-lambda moose-calendar moose-approver moose-attach-sweeper moose-gateway
# Spike tools build only with -tags spike, so make build skips them.
SPIKE_CMDS := moose-graph-spike
OTHER_CMDS := $(filter-out $(addprefix cmd/,$(SERVER_CMDS) $(SPIKE_CMDS)),$(wildcard cmd/*))
GOLANGCI_IMAGE ?= golangci/golangci-lint:v2.15.0
ALLOWED_LICENSES := MIT,BSD-2-Clause,BSD-3-Clause,Apache-2.0,ISC,MPL-2.0

.PHONY: docs-check proton-bridge-test qa-inbox-test pre-push remote-ci build test vet lint license-check test-store clean link-secrets up down logs ps lambda-drive lambda-email lambda-calendar lambda-approver lambda-sweeper approver-enroll a11y-approver relay-proxy tf-validate tf-plan e2e web-install web-typecheck web-test web-test-matrix go-test-providers web-build web-prev web-drift web-size web-licenses webfixture e2e-install e2e-web e2e-deployed screens a11y-web sandbox sandbox-down qa-mail-up qa-mail-down qa-mail-test qa-mail-host-test qa-mail-start qa-mail-stop qa-mail-status cover cover-update base-floors web-cover web-cover-update

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/ $(addprefix ./,$(OTHER_CMDS))
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS_DRIVE)" -o dist/ ./cmd/moose-drive ./cmd/moose-drive-lambda
	@if [ -d cmd/moose-email ]; then CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS_EMAIL)" -o dist/ ./cmd/moose-email; fi
	@if [ -d cmd/moose-calendar ]; then CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS_CALENDAR)" -o dist/ ./cmd/moose-calendar; fi
	@if [ -d cmd/moose-approver ]; then CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS_EMAIL)" -o dist/ ./cmd/moose-approver; fi
	@if [ -d cmd/moose-attach-sweeper ]; then CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS_EMAIL)" -o dist/ ./cmd/moose-attach-sweeper; fi
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS_GATEWAY)" -o dist/ ./cmd/moose-gateway

qa-inbox-test:
	./scripts/qa-inbox_test.sh

docs-check:
	./scripts/docs-check.sh

# The pre-push mapping and remote-ci upload tests are plain bash, about a second each.
test:
	./scripts/pre-push_test.sh
	./scripts/remote-ci_test.sh
	$(GO) test ./...

# The fast CI checks for the changed paths, before a push (docs/pre-push.md).
pre-push:
	./scripts/pre-push

vet:
	$(GO) vet ./...

lint:
	docker run --rm -v "$(CURDIR)":/app -w /app $(GOLANGCI_IMAGE) golangci-lint run

DDB_IMAGE ?= amazon/dynamodb-local:2.5.2
DDB_PORT ?= 18000

# Runs the store conformance suite against SQLite and a throwaway dynamodb-local container.
test-store:
	mkdir -p dist
	docker run -d --rm --name moose-ddb-test -p $(DDB_PORT):8000 $(DDB_IMAGE) >/dev/null && \
	for i in $$(seq 1 60); do curl -s -o /dev/null http://localhost:$(DDB_PORT)/ && break; sleep 1; done && \
	MOOSE_DYNAMO_ENDPOINT=http://localhost:$(DDB_PORT) $(GO) test -count=1 -covermode=atomic -coverprofile=dist/cover-store.out ./internal/store/... ./internal/accounts/store/... ./internal/approver/store/... ; \
	rc=$$?; docker stop moose-ddb-test >/dev/null; exit $$rc

# Coverage ratchet (tools/coverfloor). cover runs the whole suite plus the
# store conformance run and checks per-package statement coverage against
# coverage/go-floors.txt; the two profiles are merged. BASE_FLOORS_DIR holds
# the base branch copies of the floor files (CI fetches them; locally they come
# from origin/main), so a lowered or removed floor fails unless the owner put
# the coverage-floor-lower label on the PR (CI sets COVERAGE_LOWER_OK=1).
BASE_FLOORS_DIR ?= dist/base-floors
COVERFLOOR_FLAGS := $(if $(COVERAGE_LOWER_OK),-lower-ok)

base-floors:
	@mkdir -p $(BASE_FLOORS_DIR); \
	for f in coverage/go-floors.txt web/coverage-floors.json; do \
	  out=$(BASE_FLOORS_DIR)/$$(basename $$f); rm -f $$out; \
	  git show origin/main:$$f > $$out 2>/dev/null || rm -f $$out; \
	done

cover: base-floors test-store
	$(GO) test -count=1 -covermode=atomic -coverprofile=dist/cover.out ./...
	$(GO) run ./tools/coverfloor -profile dist/cover.out -profile dist/cover-store.out -floors coverage/go-floors.txt -base $(BASE_FLOORS_DIR)/go-floors.txt $(COVERFLOOR_FLAGS)

cover-update:
	$(GO) run ./tools/coverfloor -profile dist/cover.out -profile dist/cover-store.out -floors coverage/go-floors.txt -update

# modernc.org/mathutil is BSD-3-Clause, but its LICENSE wording defeats the go-licenses classifier.
license-check:
	$(GO) run github.com/google/go-licenses@v1.6.0 check ./... --allowed_licenses=$(ALLOWED_LICENSES) --ignore modernc.org/mathutil

# Mac Mini deployment (Docker Compose, no Terraform).
COMPOSE := docker compose -f deploy/compose/docker-compose.yml
SECRETS_DIR ?= $(HOME)/.config/moose/secrets

# Idempotent: symlinks secrets into the repo, skipping any source that does not exist.
link-secrets:
	@mkdir -p deploy/compose/secrets
	@for pair in .env.compose:deploy/compose/.env gdrive-sa.json:deploy/compose/secrets/gdrive-sa.json; do \
	  src="$(SECRETS_DIR)/$${pair%%:*}"; dst="$${pair#*:}"; \
	  if [ -e "$$src" ]; then ln -sfn "$$src" "$$dst" && echo "linked $$dst -> $$src"; \
	  else echo "skip $$dst: $$src not found"; fi; \
	done

up:
	$(COMPOSE) build --build-arg VERSION=$(VERSION_DRIVE)
	$(COMPOSE) up -d

down:
	$(COMPOSE) down

logs:
	$(COMPOSE) logs -f moose-drive

ps:
	$(COMPOSE) ps

# AWS deployment (Terraform roots in deploy/terraform/drive and deploy/terraform/email).
TF ?= ./scripts/terraform
TF_DIRS := deploy/terraform/drive deploy/terraform/email deploy/terraform/ci
TF_PLAN_DIR ?= deploy/terraform/email
TF_VARS ?= env/prod.tfvars

# The zip step runs on the host and bundles deploy/lambda/moose.yaml.
lambda-drive:
	mkdir -p dist/lambda
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -tags lambda.norpc -ldflags "$(LDFLAGS_DRIVE)" -o dist/lambda/bootstrap ./cmd/moose-drive-lambda
	cp deploy/lambda/moose.yaml dist/lambda/moose.yaml
	rm -f dist/moose-drive-lambda.zip
	cd dist/lambda && zip -q -X ../moose-drive-lambda.zip bootstrap moose.yaml

lambda-email:
	mkdir -p dist/lambda-email
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -tags lambda.norpc -ldflags "$(LDFLAGS_EMAIL)" -o dist/lambda-email/bootstrap ./cmd/moose-email
	cp deploy/lambda/moose-email.yaml dist/lambda-email/moose.yaml
	rm -f dist/moose-email.zip
	cd dist/lambda-email && zip -q -X ../moose-email.zip bootstrap moose.yaml

# moose-calendar serves /calendar/mcp behind the same API Gateway as moose-email, on the
# calendar/vX.Y.Z tag line. Its config enables calendar (email.calendar.enabled); the
# moose-email config keeps it off until the calendar acceptance run is recorded.
lambda-calendar:
	mkdir -p dist/lambda-calendar
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -tags lambda.norpc -ldflags "$(LDFLAGS_CALENDAR)" -o dist/lambda-calendar/bootstrap ./cmd/moose-calendar
	cp deploy/lambda/moose-calendar.yaml dist/lambda-calendar/moose.yaml
	rm -f dist/moose-calendar.zip
	cd dist/lambda-calendar && zip -q -X ../moose-calendar.zip bootstrap moose.yaml

lambda-approver:
	mkdir -p dist/lambda-approver
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -tags lambda.norpc -ldflags "$(LDFLAGS_EMAIL)" -o dist/lambda-approver/bootstrap ./cmd/moose-approver
	cp deploy/lambda/moose-approver.yaml dist/lambda-approver/moose.yaml
	rm -f dist/moose-approver.zip
	cd dist/lambda-approver && zip -q -X ../moose-approver.zip bootstrap moose.yaml

# The attachment sweeper is a bare binary: no config file, it reads MOOSE_EMAIL_ATTACH_BUCKET.
lambda-sweeper:
	mkdir -p dist/lambda-sweeper
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -tags lambda.norpc -ldflags "$(LDFLAGS_EMAIL)" -o dist/lambda-sweeper/bootstrap ./cmd/moose-attach-sweeper
	rm -f dist/moose-attach-sweeper.zip
	cd dist/lambda-sweeper && zip -q -X ../moose-attach-sweeper.zip bootstrap

# Prints the single-use passkey enrollment link for a deployed moose-approver (needs the
# email root applied and dist/moose-approver from `make build`).
approver-enroll:
	./scripts/approver-enroll.sh

# Renders every hosted page (approver, accounts, dashboard sign-in) to HTML, then runs
# axe-core over them (desktop width and 320px) in the pinned browserless Chromium image.
# Needs Docker.
AXE_IMAGE ?= ghcr.io/browserless/chromium:v2.38.1
a11y-approver:
	rm -rf dist/axe && mkdir -p dist/axe
	MOOSE_AXE_DUMP=../../dist/axe $(GO) test -count=1 -run TestDumpPagesForAxe ./internal/approver/
	MOOSE_AXE_DUMP=../../../dist/axe $(GO) test -count=1 -run TestDumpPagesForAxe ./internal/accounts/connect/
	MOOSE_AXE_DUMP=../../dist/axe $(GO) test -count=1 -run TestDumpPagesForAxe ./internal/oauthas/
	docker run --rm --entrypoint node -v "$(CURDIR)/dist/axe:/pages:ro" -v "$(CURDIR)/scripts/axe-pages.mjs:/axe-pages.mjs:ro" $(AXE_IMAGE) /axe-pages.mjs /pages

relay-proxy:
	mkdir -p dist
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/moose-relay-proxy ./cmd/moose-relay-proxy

# Validation initializes without a backend in its own data dir, so it never disturbs a root
# that was initialized against the real state bucket (a plan after tf-validate still works).
tf-validate:
	./scripts/tfvars-check.sh
	./scripts/tfplan-guard_test.sh
	@for d in $(TF_DIRS); do \
	  echo "== $$d"; \
	  TF_DATA_DIR=.terraform-validate $(TF) -chdir=$$d init -backend=false -input=false >/dev/null && TF_DATA_DIR=.terraform-validate $(TF) -chdir=$$d validate || exit 1; \
	  if [ -d $$d/tests ]; then TF_DATA_DIR=.terraform-validate $(TF) -chdir=$$d test || exit 1; fi; \
	done

tf-plan:
	$(TF) -chdir=$(TF_PLAN_DIR) plan -var-file=$(TF_VARS)

clean:
	rm -rf dist

# Smoke test against a live deployment. Needs MOOSE_URL, MOOSE_PAT (admin),
# MOOSE_E2E_QUERY, and MOOSE_E2E_DOC_ID; builds the CLI first unless MOOSE_BIN is set.
e2e:
	@if [ -z "$$MOOSE_BIN" ]; then $(MAKE) build && MOOSE_BIN="$(CURDIR)/dist/moose" ./test/e2e/smoke.sh; else ./test/e2e/smoke.sh; fi

# The web bundle (web/) is built in the pinned node image (scripts/node), committed
# under internal/webui/app and embedded in the Go binaries; nothing runs Node in
# production.
NODE ?= ./scripts/node
WEB_APP := internal/webui/app
# Initial JS (the entry chunk and its static imports) must stay under this many gzip bytes.
WEB_JS_BUDGET ?= 102400

web-install:
	MOOSE_NODE_NETWORK=1 $(NODE) npm ci

web-typecheck:
	$(NODE) npx tsc --noEmit

web-test:
	$(NODE) npx vitest run

# Vitest with v8 coverage, once per provider set like web-test-matrix, then the
# ratchet: thresholds in web/vitest.config.ts come from web/coverage-floors.json
# and tools/coverfloor -web also fails on an unrecorded rise or a lowered floor.
web-cover: base-floors
	@for p in $(PROVIDER_SETS); do \
	  echo "== web coverage, MOOSE_PROVIDERS=$$p"; \
	  MOOSE_PROVIDERS=$$p $(NODE) npm run coverage || exit 1; \
	done
	$(GO) run ./tools/coverfloor -web -summary web/coverage/coverage-summary.json -floors web/coverage-floors.json -base $(BASE_FLOORS_DIR)/coverage-floors.json $(COVERFLOOR_FLAGS)

web-cover-update:
	$(GO) run ./tools/coverfloor -web -summary web/coverage/coverage-summary.json -floors web/coverage-floors.json -update

# The suites run once per provider set: a Google-only deployment, one with
# email.microsoft.enabled and one with email.smtpimap.enabled, all against fake
# adapters (no network). The Go golden tests and the vitest fixtures read
# MOOSE_PROVIDERS.
PROVIDER_SETS ?= google google,microsoft google,smtpimap
web-test-matrix:
	@for p in $(PROVIDER_SETS); do \
	  echo "== web tests, MOOSE_PROVIDERS=$$p"; \
	  MOOSE_PROVIDERS=$$p $(NODE) npx vitest run || exit 1; \
	done

go-test-providers:
	@for p in $(PROVIDER_SETS); do \
	  echo "== go tests, MOOSE_PROVIDERS=$$p"; \
	  MOOSE_PROVIDERS=$$p $(GO) test -count=1 ./internal/accounts/... ./cmd/moose-email/... || exit 1; \
	done

# Builds into $(WEB_APP) with gzip siblings and a sorted manifest. prev/ (the
# previous release) is left alone; see web-prev.
web-build:
	$(NODE) npx vite build

# Copies the last released bundle into $(WEB_APP)/prev so a tab opened before a
# deploy still finds its hashed files. Run at release prep, after the last tag
# is cut, and commit the result. WEB_PREV_REF picks the ref (default: newest email/v* tag).
WEB_PREV_REF ?= $(shell git describe --tags --match 'email/v*' --abbrev=0 2>/dev/null)
web-prev:
	rm -rf $(WEB_APP)/prev
	@if [ -n "$(WEB_PREV_REF)" ] && git cat-file -e "$(WEB_PREV_REF):$(WEB_APP)/manifest.json" 2>/dev/null; then \
	  mkdir -p $(WEB_APP)/prev && \
	  git archive "$(WEB_PREV_REF)" $(WEB_APP)/manifest.json $(WEB_APP)/assets | tar -x -C $(WEB_APP)/prev --strip-components=3 && \
	  echo "web-prev: copied $(WEB_PREV_REF)"; \
	else echo "web-prev: no released bundle at '$(WEB_PREV_REF)', prev/ left empty"; fi

# Rebuilds and fails on any output under $(WEB_APP): modified, deleted or untracked files.
web-drift: web-build
	@out="$$(git status --porcelain --untracked-files=all -- $(WEB_APP))"; \
	if [ -n "$$out" ]; then echo "web-drift: committed bundle differs from a fresh build:"; echo "$$out"; exit 1; fi; \
	echo "web-drift: ok"

web-size:
	@$(NODE) node size.mjs ../$(WEB_APP) $(WEB_JS_BUDGET)

# Every production dependency, transitive ones included, must carry an allowed license.
comma := ,
web-licenses:
	MOOSE_NODE_NETWORK=1 $(NODE) npx --yes license-checker@25.0.1 --production --excludePrivatePackages --onlyAllow "$(subst $(comma),;,$(ALLOWED_LICENSES))"

# ---- browser tests: the workspace against a seeded local stack ----
#
# test/web/fixture is a moose-email plus moose-approver stack on one origin over
# sqlite with fake provider adapters and a software passkey; the Playwright
# specs in test/web run in the pinned playwright image (Chromium and WebKit)
# against it, once for a Google-only deployment, once with
# email.microsoft.enabled and once with email.smtpimap.enabled (the cases tagged
# @smtpimap) and once with email.proton.enabled (the cases tagged @proton). Only Docker is needed on the host.
PLAYWRIGHT ?= ./scripts/playwright
E2E_PROJECTS ?= chromium-google chromium-microsoft chromium-smtpimap chromium-proton webkit-google webkit-microsoft webkit-smtpimap webkit-proton
# E2E_SHARD=1/2 runs one shard of the matrix (Playwright --shard).
E2E_SHARD ?=
E2E_FLAGS := $(addprefix --project=,$(E2E_PROJECTS)) $(if $(E2E_SHARD),--shard=$(E2E_SHARD))
FIXTURE_COMMIT := $(shell git rev-parse --short=12 HEAD 2>/dev/null || echo unknown)

webfixture:
	mkdir -p dist
	CGO_ENABLED=0 $(GO) build -trimpath -o dist/webfixture ./test/web/fixture

e2e-install:
	MOOSE_PLAYWRIGHT_NETWORK=1 $(PLAYWRIGHT) npm ci --fetch-timeout=60000 --fetch-retries=5

# Every flow, in every project. Results land in test/web/results and
# test/web/test-results (traces and failure screenshots).
e2e-web: webfixture e2e-install
	MOOSE_FIXTURE_COMMIT=$(FIXTURE_COMMIT) $(PLAYWRIGHT) npx playwright test $(E2E_FLAGS)

# The @deployed specs against a deployed environment (MOOSE_E2E_BASE_URL and the
# MOOSE_E2E_* variables in docs/qa-environment.md), Chromium only.
e2e-deployed: e2e-install
	MOOSE_PLAYWRIGHT_NETWORK=1 $(PLAYWRIGHT) npx playwright test --project chromium-deployed

# The screenshot matrix: every screen at 320, 390, 768, 1280, 1440 and 2000 in light
# and dark. Output: test/web/screenshots/<commit>/<project>-<width>-<scheme>-<state>.png
# and a manifest naming environment, fixture and commit.
screens: webfixture e2e-install
	MOOSE_E2E_SET=screens MOOSE_FIXTURE_COMMIT=$(FIXTURE_COMMIT) $(PLAYWRIGHT) npx playwright test $(E2E_FLAGS)

# axe-core over the workspace states (dialog, sheet, row expanded, select mode,
# bulk review) at 320 and 1280, light and dark, in browserless Chromium.
a11y-web: webfixture
	docker run --rm --entrypoint sh \
	  -v "$(CURDIR)/dist/webfixture:/webfixture:ro" \
	  -v "$(CURDIR)/scripts/axe-pages.mjs:/axe-pages.mjs:ro" \
	  -v "$(CURDIR)/scripts/axe-web.sh:/axe-web.sh:ro" \
	  $(AXE_IMAGE) /axe-web.sh

# The web fixture with a Mailpit outbox (deploy/sandbox/compose.yaml): the app
# at http://localhost:8101, every approved mail at http://localhost:8025.
sandbox: webfixture
	docker compose -f deploy/sandbox/compose.yaml up -d --wait

sandbox-down:
	docker compose -f deploy/sandbox/compose.yaml down -v

# ---- QA mail host: stock Maddy, recipients alice@qa.test and bob@qa.test only ----
#
# deploy/qa-mail/compose.yaml is the same file locally, in CI and on the QA EC2
# host. Local: the containerized Go runner joins the compose network
# (MOOSE_GO_NETWORK) and dials the service name "maddy"; the test cert has that
# SAN. CI (GO=go, native runner) dials the loopback-published ports:
# make qa-mail-test GO=go QAMAIL_ADDR=localhost
QA_MAIL_COMPOSE := docker compose -f deploy/qa-mail/compose.yaml --profile peer
export QA_MAIL_TLS_DIR := $(CURDIR)/dist/qa-mail/tls
export QA_MAIL_ALICE_PASSWORD ?= alice-local-test-only
export QA_MAIL_BOB_PASSWORD ?= bob-local-test-only
QAMAIL_ADDR ?= maddy
QAMAIL_NETWORK ?= qa-mail_qa-mail-net

qa-mail-up:
	./deploy/qa-mail/dev-tls.sh
	$(QA_MAIL_COMPOSE) up -d --wait --force-recreate
	./deploy/qa-mail/seed.sh

qa-mail-down:
	$(QA_MAIL_COMPOSE) down -v

QAMAIL_ENV = MOOSE_QAMAIL_ADDR=$(QAMAIL_ADDR) MOOSE_QAMAIL_CA=dist/qa-mail/tls/ca.pem MOOSE_QAMAIL_ALICE_PASSWORD=$(QA_MAIL_ALICE_PASSWORD) MOOSE_QAMAIL_BOB_PASSWORD=$(QA_MAIL_BOB_PASSWORD) \
	  MOOSE_GO_NETWORK=$(QAMAIL_NETWORK) MOOSE_GO_DOCKER_SOCK=1

qa-mail-test: qa-mail-up
	$(QAMAIL_ENV) $(GO) test -count=1 -tags qamail ./test/qamail/
	$(QAMAIL_ENV) $(GO) test -count=1 -tags qamail ./internal/email/smtpimap/
	$(QAMAIL_ENV) $(GO) test -count=1 -tags qamail -run TestSmtpImapAndCalendarOnlyShareAddress ./internal/accounts/connect/

# QA mail host lifecycle (scripts/qa-mail). The host tests need no AWS: idle
# logic, reconcile digest handling and the heartbeat run in a pinned alpine
# container with stubs. start, stop and status talk to the QA account through
# scripts/aws.
QA_MAIL_TEST_IMAGE := alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f
export QA_ENV_DIR ?= deploy/terraform/email

qa-mail-host-test:
	docker run --rm -v "$(CURDIR):/src:ro" -w /src $(QA_MAIL_TEST_IMAGE) sh -c \
	  'apk add -q --no-cache bash >/dev/null && sh deploy/qa-mail/host/idle_test.sh && sh deploy/qa-mail/host/reconcile_test.sh && sh deploy/qa-mail/host/zone_ns_test.sh && bash scripts/qa-mail_heartbeat_test.sh'

qa-mail-start:
	./scripts/qa-mail start

qa-mail-stop:
	./scripts/qa-mail stop

qa-mail-status:
	./scripts/qa-mail status

# ---- remote CI: the heavy suites on on-demand CodeBuild (docs/remote-ci.md) ----
# make remote-ci TARGET=pre-push|cover|e2e-web, or TARGET=e2e-web-shard SHARDS=2.
remote-ci:
	./scripts/remote-ci run $(TARGET) $(if $(SHARDS),--shards $(SHARDS))

# ---- Proton Mail Bridge acceptance (docs/acceptance/proton-bridge.md) ----
#
# Runs the tagged harness against a Bridge on the host's loopback. Not in CI:
# it needs the account's values, which only scripts/proton-env-run supplies
# from $MOOSE_PROTON_ENV_FILE:
#   scripts/proton-env-run make proton-bridge-test
# The Go container cannot see the host's 127.0.0.1, so the harness dials
# PROTON_DIAL_HOST (default host.docker.internal) and TLS still names the
# configured host. Only MOOSE_ names reach the container, so the values are
# renamed here.
PROTON_DIAL_HOST ?= host.docker.internal

# PROTON_BRIDGE_PROFILE picks which set of values to read (ten, plus an optional
# CERT_SHA256 whose absence skips the captured-pin cross-check): unset reads
# PROTON_BRIDGE_*, a name such as mini reads PROTON_MINI_BRIDGE_*. Profile
# names come from the environment, never from this file.
proton-bridge-test:
	@set -e; \
	pfx=PROTON_BRIDGE_; \
	case "$${PROTON_BRIDGE_PROFILE:-}" in *[!A-Za-z0-9_]*) echo "PROTON_BRIDGE_PROFILE must match [A-Za-z0-9_]+" >&2; exit 2;; esac; \
	if [ -n "$${PROTON_BRIDGE_PROFILE:-}" ]; then pfx="PROTON_$$(printf %s "$$PROTON_BRIDGE_PROFILE" | tr a-z A-Z)_BRIDGE_"; fi; \
	eval "h=\$${$${pfx}IMAP_HOST:-}"; \
	test -n "$$h" || { echo "run through scripts/proton-env-run with $${pfx}* set" >&2; exit 2; }; \
	for n in IMAP_HOST IMAP_PORT IMAP_USERNAME IMAP_PASSWORD IMAP_SECURITY SMTP_HOST SMTP_PORT SMTP_USERNAME SMTP_PASSWORD SMTP_SECURITY CERT_SHA256; do \
	  eval "v=\$${$${pfx}$$n:-}"; export "MOOSE_PROTON_BRIDGE_$$n=$$v"; \
	done; \
	export MOOSE_PROTON_BRIDGE_REAL_SEND_TO="$${PROTON_BRIDGE_REAL_SEND_TO:-}"; \
	export MOOSE_PROTON_BRIDGE_DIAL_HOST=$(PROTON_DIAL_HOST); \
	$(GO) test -count=1 -v -tags protonbridge -run TestProtonBridge ./internal/email/smtpimap/
