#!/usr/bin/env bash
# The single-quoted scripts below are expanded inside the containers, on purpose.
# shellcheck disable=SC2016
# pre-pr.sh: run, on your machine, the checks our GitLab pipeline runs on a merge request.
#
# Needs only Docker and git. Every tool runs in a container pinned to the image CI uses; the
# tests get a throwaway PostgreSQL on a private Docker network, removed on exit.
# Usage: scripts/pre-pr.sh [--quick] [--no-docker-pull] [--help]
#
# Canonical copy: open/bolha/ajuda, scripts/pre-pr.sh. Every app carries a copy that differs only
# in the "Per-repo settings" block below; change the canonical one first, then copy it.
# The shared CI stage it mirrors: open/base/ci-templates, security.yml.
set -u

# ---------------------------------------------------------------- Per-repo settings
APP=aprova
GO_IMAGE=golang:1.26-alpine     # the image of the `test` job
PG_IMAGE=postgres:17-alpine     # the `test` job's service (empty: no database)
# environment of the postgres container, one VAR=value per line
PG_ENV='POSTGRES_PASSWORD=admin'
# environment of the test containers, one VAR=value per line (the database answers as `postgres`)
TEST_ENV='APROVA_TEST_DB_HOST=postgres
APROVA_TEST_DB_PORT=5432
APROVA_TEST_DB_NAME=aprova_test
APROVA_TEST_DB_OWNER_PASSWORD=admin'
# runs once the database is up (create roles, load a schema); $PG is the container
pg_setup() {
	docker exec "$PG" psql -q -U postgres -c "CREATE ROLE aprova LOGIN PASSWORD 'aprova'" -c "CREATE DATABASE aprova_test" &&
		docker exec -i "$PG" psql -q -U postgres -d aprova_test -v ON_ERROR_STOP=1 -f - <"$SNAP/schema.sql"
}
# the rest of the test stage, after gofmt and vet: test_step NAME SCRIPT runs SCRIPT in GO_IMAGE
# with the database; ctr_step NAME IMAGE SCRIPT runs it in another image
repo_tests() {
	test_step "go test (PostgreSQL)" 'go test -p 1 ./...'
	# the same module list as .gitlab-ci.yml and AGENTS.md
	test_step "go build without each module" 'for t in agent forgejo gitlab lemmy mastodon peertube writefreely; do go build -tags no_$t ./... || exit 1; done'
}
# ---------------------------------------------------------------- end of per-repo settings

# Images and versions of the shared security stage (open/base/ci-templates, security.yml).
BL_IMAGE=ghcr.io/betterleaks/betterleaks:v1.10.1
TRIVY_IMAGE=aquasec/trivy:latest
SEC_GO_IMAGE=golang:alpine
SEMGREP_IMAGE=semgrep/semgrep:latest
POUTINE_IMAGE=ghcr.io/boostsecurityio/poutine:latest
HADOLINT_IMAGE=registry.gutocarvalho.net/images/hadolint:2.15.1-1207
SHELLCHECK_IMAGE=koalaman/shellcheck-alpine:stable
YAMLLINT_IMAGE=pipelinecomponents/yamllint:latest
GOVULNCHECK_VERSION=v1.9.0      # the `test` job's pin; the security stage uses @latest
GO_MOD_VOLUME=pre-pr-gomod      # caches kept between runs: docker volume rm pre-pr-gomod pre-pr-gobuild pre-pr-trivy
GO_BUILD_VOLUME=pre-pr-gobuild
TRIVY_VOLUME=pre-pr-trivy

usage() {
	cat <<EOF
Usage: scripts/pre-pr.sh [--quick] [--no-docker-pull] [--help]

Runs locally what the GitLab pipeline runs on a merge request, each tool in the container CI uses:
  blocking     gofmt, go vet, the tests (with a throwaway PostgreSQL when CI has one),
               govulncheck, betterleaks (working tree + this branch's commits), trivy
  informative  gosec, semgrep, shellcheck, hadolint, yamllint, poutine

It checks the files git would commit (tracked, plus untracked ones that are not ignored), as a
copy, so a local .env or data/ never reaches a scanner. Nothing is sent anywhere except what CI
also fetches: images, Go modules, the vulnerability databases and semgrep's rules.

  --quick           gofmt, go vet, the tests and betterleaks only
  --no-docker-pull  use the images already on this machine (default: pull, CI uses floating tags)
  --help            this text

Exit status: 0 when every blocking check passed, 1 when one failed, 2 when it could not run.
Paste the summary at the end into your merge request.
EOF
}

QUICK=0
PULL=1
for arg in "$@"; do
	case "$arg" in
	--quick) QUICK=1 ;;
	--no-docker-pull) PULL=0 ;;
	-h | --help) usage; exit 0 ;;
	*) printf 'unknown option: %s\n\n' "$arg" >&2; usage >&2; exit 2 ;;
	esac
done

ROOT=$(cd "$(dirname "$0")/.." && pwd) || exit 2
cd "$ROOT" || exit 2
command -v docker >/dev/null 2>&1 || { echo "pre-pr: docker is required" >&2; exit 2; }
docker info >/dev/null 2>&1 || { echo "pre-pr: the Docker daemon is not answering" >&2; exit 2; }

GIT=0
if command -v git >/dev/null 2>&1 && [ "$(git rev-parse --show-toplevel 2>/dev/null)" = "$ROOT" ]; then
	GIT=1
fi

RUN_ID="$APP-$$"
LABEL="pre-pr.run=$RUN_ID"
NET=""
PG=""
WORK=$(mktemp -d "${PRE_PR_TMPDIR:-${TMPDIR:-/tmp}}/pre-pr.XXXXXX") || exit 2
SNAP="$WORK/src"
BLOCK_FAILED=0
INFO_COUNT=0
SUMMARY=""

cleanup() {
	ids=$(docker ps -aq --filter "label=$LABEL" 2>/dev/null)
	for id in $ids; do docker rm -f "$id" >/dev/null 2>&1; done
	[ -n "$NET" ] && docker network rm "$NET" >/dev/null 2>&1
	rm -rf "$WORK"
}
trap cleanup EXIT
trap 'echo; echo "pre-pr: interrupted"; exit 130' INT TERM

# record RESULT NAME NOTE: one summary line
record() {
	SUMMARY="$SUMMARY$(printf '%-4s  %-34s %s' "$1" "$2" "$3")
"
	case "$1" in
	FAIL) BLOCK_FAILED=1 ;;
	INFO) INFO_COUNT=$((INFO_COUNT + 1)) ;;
	esac
}

# step NAME block|info CMD...: run CMD, print PASS/FAIL/INFO and the end of its output when not clean
step() {
	name=$1 kind=$2
	shift 2
	log="$WORK/step.log"
	printf '==> %s\n' "$name"
	if "$@" >"$log" 2>&1; then
		echo "    PASS"
		record PASS "$name" ""
		return 0
	fi
	if [ "$kind" = block ]; then
		echo "    FAIL (blocking)"
		record FAIL "$name" "blocking"
	else
		echo "    INFO (informative, does not block)"
		record INFO "$name" "findings, informative"
	fi
	tail -n 80 "$log" | sed 's/^/    | /'
	return 1
}

# note NAME TEXT: a step that did not run, and why
note() {
	printf '==> %s\n    INFO %s\n' "$1" "$2"
	record INFO "$1" "$2"
}

dk() { docker run --rm --label "$LABEL" "$@"; }

# go_run IMAGE SCRIPT [docker args...]: SCRIPT in a Go image, source read-only at /src
go_run() {
	img=$1 script=$2
	shift 2
	dk -v "$SNAP:/src:ro" -w /src \
		-v "$GO_MOD_VOLUME:/go/pkg/mod" -v "$GO_BUILD_VOLUME:/root/.cache/go-build" \
		-e CGO_ENABLED=0 "$@" --entrypoint "" "$img" sh -ec "$script"
}

# test_step NAME SCRIPT: a step of the test job, with its environment and the database
test_step() {
	set -- "$1" "$2" --env-file "$WORK/test.env"
	[ -n "$NET" ] && set -- "$@" --network "$NET"
	step "$1" block go_run "$GO_IMAGE" "$2" "${@:3}"
}

# ctr_step NAME IMAGE SCRIPT: a blocking test-stage job in another image (source read-only at /src)
ctr_step() {
	step "$1" block dk -v "$SNAP:/src:ro" -w /src --entrypoint "" "$2" sh -ec "$3"
}

# ---------------------------------------------------------------- the copy that gets checked
mkdir -p "$SNAP"
if [ "$GIT" = 1 ]; then
	git ls-files -z -c -o --exclude-standard |
		while IFS= read -r -d '' f; do
			if [ -e "$f" ] || [ -L "$f" ]; then printf '%s\0' "$f"; fi
		done |
		tar --null -T - -cf - | tar -xf - -C "$SNAP" || { echo "pre-pr: could not copy the tree" >&2; exit 2; }
	SCOPE="tracked + untracked files git would commit"
else
	tar --exclude=./.git -cf - . | tar -xf - -C "$SNAP" || { echo "pre-pr: could not copy the tree" >&2; exit 2; }
	SCOPE="every file (not a git checkout)"
fi
NFILES=$(find "$SNAP" -type f | wc -l | tr -d ' ')
printf '%s\n' "$PG_ENV" | sed '/^$/d' >"$WORK/pg.env"
printf '%s\n' "$TEST_ENV" | sed '/^$/d' >"$WORK/test.env"

HEAD_DESC="(no git)"
[ "$GIT" = 1 ] && HEAD_DESC="$(git rev-parse --short HEAD 2>/dev/null)$(git diff --quiet HEAD 2>/dev/null || echo '+changes')"
echo "pre-pr: $APP at $HEAD_DESC, $NFILES files ($SCOPE)"

if ! dk -v "$SNAP:/src:ro" --entrypoint "" "$BL_IMAGE" test -f /src/go.mod >/dev/null 2>&1; then
	if ! docker image inspect "$BL_IMAGE" >/dev/null 2>&1 && ! docker pull -q "$BL_IMAGE" >/dev/null 2>&1; then
		echo "pre-pr: could not pull $BL_IMAGE" >&2
	else
		echo "pre-pr: Docker cannot see $WORK (not shared with the Docker VM?)." >&2
		echo "        Set PRE_PR_TMPDIR to a directory it can see, e.g. PRE_PR_TMPDIR=\$HOME/.cache" >&2
	fi
	exit 2
fi

# ---------------------------------------------------------------- images
IMAGES="$GO_IMAGE $BL_IMAGE"
[ -n "$PG_IMAGE" ] && IMAGES="$IMAGES $PG_IMAGE"
[ "$QUICK" = 0 ] && IMAGES="$IMAGES $SEC_GO_IMAGE $TRIVY_IMAGE $SEMGREP_IMAGE $POUTINE_IMAGE $HADOLINT_IMAGE $SHELLCHECK_IMAGE $YAMLLINT_IMAGE"
if [ "$PULL" = 1 ]; then
	echo "pre-pr: pulling images (skip with --no-docker-pull)"
	for img in $IMAGES; do
		docker pull -q "$img" >/dev/null 2>&1 || echo "    could not pull $img (using a local copy if there is one)"
	done
fi

# ---------------------------------------------------------------- test stage
step "gofmt" block go_run "$GO_IMAGE" 'out=$(gofmt -l .); [ -z "$out" ] || { echo "not gofmt-formatted (run gofmt -w):"; echo "$out"; exit 1; }'
step "go vet" block go_run "$GO_IMAGE" 'go vet ./...'

db_up() {
	NET="pre-pr-$RUN_ID"
	PG="pre-pr-pg-$RUN_ID"
	docker network create --label "$LABEL" "$NET" >/dev/null || return 1
	docker run -d --label "$LABEL" --name "$PG" --network "$NET" --network-alias postgres \
		--env-file "$WORK/pg.env" "$PG_IMAGE" >/dev/null || return 1
	# the socket answers during the image's init, TCP only once the real server is up
	i=0
	until docker exec "$PG" pg_isready -h 127.0.0.1 -U postgres -q >/dev/null 2>&1; do
		i=$((i + 1))
		[ "$i" -gt 90 ] && { echo "postgres did not start"; docker logs "$PG" 2>&1 | tail -20; return 1; }
		sleep 1
	done
	pg_setup
}

DB_OK=1
if [ -n "$PG_IMAGE" ]; then
	step "PostgreSQL for the tests" block db_up || DB_OK=0
fi
if [ "$DB_OK" = 1 ]; then
	repo_tests
else
	note "tests" "not run: the database did not start"
	BLOCK_FAILED=1
fi

if [ "$QUICK" = 0 ]; then
	step "govulncheck (test job)" block go_run "$GO_IMAGE" \
		"go install golang.org/x/vuln/cmd/govulncheck@$GOVULNCHECK_VERSION && \"\$(go env GOPATH)/bin/govulncheck\" ./..."
	step "govulncheck (security stage)" block go_run "$SEC_GO_IMAGE" \
		'go install golang.org/x/vuln/cmd/govulncheck@latest && "$(go env GOPATH)/bin/govulncheck" ./...' -e GOTOOLCHAIN=auto
fi

# ---------------------------------------------------------------- secrets
# CI's betterleaks config: the repo's .gitleaks.toml (or the default rules) plus the house rules
# of security.yml; keep them in sync. Findings are always redacted. Never pass -v/--validation:
# validation sends what was found to the provider.
mkdir -p "$WORK/bl"
if [ -f "$SNAP/.gitleaks.toml" ]; then
	printf '[extend]\npath = "/src/.gitleaks.toml"\n\n' >"$WORK/bl/betterleaks.toml"
else
	printf '[extend]\nuseDefault = true\n\n' >"$WORK/bl/betterleaks.toml"
fi
cat >>"$WORK/bl/betterleaks.toml" <<'TOML'
# House rules: secrets the default ruleset misses (tokens without a known prefix).
[[rules]]
id = "authorization-hex-token"
description = "Hex token in an authorization field (e.g. the Latitude.sh lsh CLI config)"
regex = '''(?i)["']?authorization["']?\s*[:=]\s*["']([0-9a-f]{32,64})["']'''
secretGroup = 1
keywords = ["authorization"]

[[rules]]
id = "latitude-api-token"
description = "Latitude.sh API token in a variable or setting"
regex = '''(?i)latitude(?:[_-]?sh)?[_-]?(?:api[_-]?)?(?:token|key|auth)["']?\s*[:=]\s*["']?([0-9a-f]{32,64})\b'''
secretGroup = 1
keywords = ["latitude"]

[[rules]]
id = "url-with-password"
description = "URL with a password embedded (scheme://user:password@host)"
regex = '''[a-z][a-z0-9+.-]{1,15}://[a-z0-9._%-]{1,64}:([^\s/@'"$`{}<>*]{8,})@[a-z0-9-]+(?:\.[a-z0-9-]+)+'''
secretGroup = 1
entropy = 3.0
keywords = ["://"]
TOML
printf '{{ range . }}  {{ .RuleID }}  {{ .File }}:{{ .StartLine }}{{ if .Commit }}  commit {{ printf "%%.12s" .Commit }}{{ end }}\n{{ end }}' >"$WORK/bl/findings.tmpl"

bl() { # bl SRC ARGS...: betterleaks on SRC mounted read-only at /src
	src=$1
	shift
	dk -v "$src:/src:ro" -v "$WORK/bl:/cfg:ro" \
		-e GIT_CONFIG_COUNT=1 -e GIT_CONFIG_KEY_0=safe.directory -e GIT_CONFIG_VALUE_0='*' \
		--entrypoint "" "$BL_IMAGE" betterleaks "$@" --config /cfg/betterleaks.toml \
		--redact --no-banner --no-color --exit-code 1 \
		-f template --report-template /cfg/findings.tmpl --report-path -
}
step "betterleaks (working tree)" block bl "$SNAP" dir /src

BASE=""
if [ "$GIT" = 1 ]; then
	for ref in origin/main origin/HEAD; do
		if git rev-parse -q --verify "$ref^{commit}" >/dev/null 2>&1; then BASE=$ref; break; fi
	done
fi
if [ "$GIT" = 0 ]; then
	note "betterleaks (branch commits)" "skipped: not a git checkout"
elif [ ! -d "$ROOT/.git" ]; then
	note "betterleaks (branch commits)" "skipped: a git worktree; run it from the main checkout"
elif [ -z "$BASE" ]; then
	note "betterleaks (branch commits)" "skipped: no origin/main (git fetch origin)"
else
	AHEAD=$(git rev-list --count "$BASE..HEAD" 2>/dev/null || echo 0)
	if [ "$AHEAD" = 0 ]; then
		record PASS "betterleaks (branch commits)" "no commits ahead of $BASE"
		printf '==> betterleaks (branch commits)\n    PASS (no commits ahead of %s)\n' "$BASE"
	else
		step "betterleaks (branch commits)" block bl "$ROOT" git /src --log-opts="$BASE..HEAD"
	fi
fi

if [ "$QUICK" = 0 ]; then
	note "trufflehog" "not run locally: CI fails only on credentials it verifies live, which sends them to the provider"
	step "trivy" block dk -v "$SNAP:/src:ro" -w /src -v "$TRIVY_VOLUME:/root/.cache/trivy" --entrypoint "" "$TRIVY_IMAGE" \
		trivy fs --no-progress --scanners vuln,secret,misconfig --severity CRITICAL --ignore-unfixed --exit-code 1 .

	# ------------------------------------------------------------ informative (allow_failure in CI)
	step "gosec" info go_run "$SEC_GO_IMAGE" \
		'go install github.com/securego/gosec/v2/cmd/gosec@latest && "$(go env GOPATH)/bin/gosec" -severity medium -confidence medium ./...' -e GOTOOLCHAIN=auto
	step "semgrep" info dk -v "$SNAP:/src:ro" -w /src --entrypoint "" "$SEMGREP_IMAGE" \
		semgrep --config=auto --error --severity=ERROR .
	if [ -n "$(find "$SNAP" -type f -name '*.sh' | head -1)" ]; then
		step "shellcheck" info dk -v "$SNAP:/src:ro" -w /src --entrypoint "" "$SHELLCHECK_IMAGE" \
			sh -c "find . -path ./.git -prune -o -type f -name '*.sh' -exec shellcheck {} +"
	else
		note "shellcheck" "skipped: no *.sh (CI skips it too)"
	fi
	if [ -n "$(find "$SNAP" -type f -name 'Dockerfile*' | head -1)" ]; then
		step "hadolint" info dk -v "$SNAP:/src:ro" -w /src --entrypoint "" "$HADOLINT_IMAGE" \
			sh -c "find . -type f -name 'Dockerfile*' -exec hadolint {} +"
	else
		note "hadolint" "skipped: no Dockerfile (CI skips it too)"
	fi
	if [ -n "$(find "$SNAP" -type f \( -name '*.yml' -o -name '*.yaml' \) | head -1)" ]; then
		step "yamllint" info dk -v "$SNAP:/src:ro" -w /src --entrypoint "" "$YAMLLINT_IMAGE" \
			sh -c 'if ls .yamllint* >/dev/null 2>&1; then yamllint .; else yamllint -d "{extends: relaxed, rules: {line-length: disable}}" .; fi'
	else
		note "yamllint" "skipped: no YAML (CI skips it too)"
	fi
	step "poutine" info dk -v "$SNAP:/src:ro" -w /src --entrypoint "" "$POUTINE_IMAGE" \
		poutine analyze_local .
fi

# ---------------------------------------------------------------- summary
MODE=full
[ "$QUICK" = 1 ] && MODE=quick
if [ "$BLOCK_FAILED" = 1 ]; then RESULT="FAIL (a blocking check failed)"; else RESULT="PASS"; fi
[ "$BLOCK_FAILED" = 0 ] && [ "$INFO_COUNT" -gt 0 ] && RESULT="PASS ($INFO_COUNT informative, see above)"
echo
echo "---------------------------------------------------------------- pre-pr summary"
printf 'pre-pr.sh %s: %s at %s, %s UTC\n' "$MODE" "$APP" "$HEAD_DESC" "$(date -u '+%Y-%m-%d %H:%M')"
printf '%s' "$SUMMARY"
echo "result: $RESULT"
[ "$BLOCK_FAILED" = 0 ]
