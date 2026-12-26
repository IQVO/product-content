#!/usr/bin/env bash
# Chart render assertions for product-content: Postgres and Kafka are the only runtime,
# so the mandatory configuration has no silent default, no *_MODE is ever
# rendered, the consumer group id is a stable chart value, the pod is hardened
# and has room to shut down, and the env cmd/api reads is the env the chart
# renders.
# Run: bash charts/product-content/tests/render_test.sh   (needs helm)
set -euo pipefail

chart_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repo_dir="$(cd "$chart_dir/../.." && pwd)"
release=product-content
# Dummy values, no password: the chart refuses to render without a database
# source, Kafka brokers and the offer-availability consumer group. None is
# ever dialled.
groups=(offerAvailabilityConsumerGroup:product-content-offer-availability)
base=(--set database.url=postgres://u@example.invalid:5432/db
  --set kafka.brokers=kafka.example.invalid:9092)
for g in "${groups[@]}"; do base+=(--set "config.${g%%:*}=${g#*:}"); done
# Every optional value set, so every env var cmd/api can read is rendered.
everything=(--set config.outboxRelayInterval=2s
  --set config.shutdownDrainDelay=5s
  --set database.migrationsUrl=postgres://u@example.invalid:5432/direct
  --set autoscaling.api.enabled=true --set ingress.enabled=true --set gatewayApi.enabled=true)

fail() { echo "FAIL: $*" >&2; exit 1; }
command -v helm >/dev/null || fail "helm is not installed"

configmap="$(helm template "$release" "$chart_dir" "${base[@]}" --show-only templates/configmap.yaml)"
api_deployment="$(helm template "$release" "$chart_dir" "${base[@]}" --show-only templates/deployment.yaml)"
configmap_name="$(awk '/^  name:/ {print $2; exit}' <<<"$configmap")"
[[ -n "$configmap_name" ]] || fail "could not read the ConfigMap name"

# Every non-secret config value is rendered into the chart ConfigMap, and the api
# Deployment -- the only workload -- must mount it with envFrom, or a value that
# is only in the ConfigMap silently does nothing.
grep -A3 'envFrom:' <<<"$api_deployment" | grep -q 'configMapRef:' \
  || fail "api Deployment does not mount the ConfigMap via envFrom"
grep -A3 'envFrom:' <<<"$api_deployment" | grep -q "name: $configmap_name" \
  || fail "api Deployment envFrom does not reference ConfigMap $configmap_name"
grep -q 'checksum/config:' <<<"$api_deployment" || fail "the pods must roll when the ConfigMap changes (checksum/config)"

# A tuned config.* value reaches the ConfigMap the api mounts and the container env.
tuned="$(helm template "$release" "$chart_dir" "${base[@]}" --set config.outboxRelayInterval=7s --set config.outboxMaxAttempts=5 \
  --show-only templates/configmap.yaml)"
grep -q 'OUTBOX_RELAY_INTERVAL: "7s"' <<<"$tuned" || fail "config.outboxRelayInterval is not rendered into the ConfigMap"
grep -q 'OUTBOX_MAX_ATTEMPTS: "5"' <<<"$tuned" || fail "config.outboxMaxAttempts is not rendered into the ConfigMap"

# The relay attempt cap defaults to 20 and 0 (unlimited) is rendered as is.
grep -q 'OUTBOX_MAX_ATTEMPTS: "20"' <<<"$configmap" || fail "OUTBOX_MAX_ATTEMPTS must default to 20"
grep -A1 'name: OUTBOX_MAX_ATTEMPTS' <<<"$api_deployment" | grep -q 'value: "20"' \
  || fail "api Deployment does not set OUTBOX_MAX_ATTEMPTS"
unlimited="$(helm template "$release" "$chart_dir" "${base[@]}" --set config.outboxMaxAttempts=0 --show-only templates/configmap.yaml)"
grep -q 'OUTBOX_MAX_ATTEMPTS: "0"' <<<"$unlimited" || fail "config.outboxMaxAttempts=0 is not rendered"
zero_drain="$(helm template "$release" "$chart_dir" "${base[@]}" --set config.shutdownDrainDelay=0 --show-only templates/configmap.yaml)"
grep -q 'SHUTDOWN_DRAIN_DELAY: "0"' <<<"$zero_drain" || fail "config.shutdownDrainDelay=0 is not rendered"

# Chart vs binary: every env var cmd/api reads must be rendered into the
# Deployment when every optional value is set. The names come from the binary's
# own os.Getenv / getenv("...") / env("...") literals and from the consumer
# spec table's *_CONSUMER_GROUP literals (read through a variable), so a new
# variable in cmd/api fails this test until the chart renders it.
binary_env() {
  {
    grep -ohE '(Getenv|getenv|env)\("[A-Z][A-Z0-9_]*"' "$repo_dir"/cmd/api/*.go --exclude='*_test.go' | sed -E 's/.*\("//; s/"$//'
    grep -ohE '"[A-Z][A-Z0-9_]*_CONSUMER_GROUP"' "$repo_dir"/cmd/api/*.go --exclude='*_test.go' | tr -d '"'
  } | sort -u
}
# Word splitting is safe: the names are [A-Z0-9_] only (bash 3.2 has no mapfile).
# shellcheck disable=SC2207
api_vars=($(binary_env))
(( ${#api_vars[@]} >= 9 )) || fail "found only ${#api_vars[@]} env names in cmd/api; the scan is looking in the wrong place"
full_deployment="$(helm template "$release" "$chart_dir" "${base[@]}" "${everything[@]}" --show-only templates/deployment.yaml)"
for var in "${api_vars[@]}" DATABASE_URL MIGRATIONS_DATABASE_URL KAFKA_BROKERS OFFER_AVAILABILITY_CONSUMER_GROUP \
  HTTP_ADDR LOG_LEVEL OUTBOX_RELAY_INTERVAL OUTBOX_MAX_ATTEMPTS SHUTDOWN_DRAIN_DELAY; do
  grep -q "name: $var\$" <<<"$full_deployment" || fail "the api Deployment does not render $var, which cmd/api reads"
done

# Every key the ConfigMap renders is a variable cmd/api reads (no dead keys), and
# the ConfigMap never carries a DSN.
full_configmap="$(helm template "$release" "$chart_dir" "${base[@]}" "${everything[@]}" --show-only templates/configmap.yaml)"
api_known=" ${api_vars[*]} "
while read -r key; do
  [[ "$api_known" == *" $key "* ]] || fail "ConfigMap key $key is read by no binary"
done < <(awk '/^data:/ {d=1; next} d && /^  [A-Z]/ {sub(/:.*/, ""); sub(/^  /, ""); print}' <<<"$full_configmap")
if grep -qE '^  (MIGRATIONS_)?DATABASE_URL:' <<<"$full_configmap"; then fail "a DSN must never land in the ConfigMap"; fi

# The mandatory configuration is rendered from values.
env_value() { # env_value <rendered> <NAME>
  grep -A1 "name: $2\$" <<<"$1" | grep -m1 'value:' | sed -E 's/.*value: "?//; s/"$//'
}
[[ "$(env_value "$api_deployment" KAFKA_BROKERS)" == "kafka.example.invalid:9092" ]] || fail "KAFKA_BROKERS is not rendered from kafka.brokers"
grep -q '^  KAFKA_BROKERS: "kafka.example.invalid:9092"' <<<"$configmap" || fail "the ConfigMap does not carry KAFKA_BROKERS"
for kv in 'OFFER_AVAILABILITY_CONSUMER_GROUP=product-content-offer-availability'; do
  [[ "$(env_value "$api_deployment" "${kv%%=*}")" == "${kv#*=}" ]] || fail "the api Deployment does not render $kv"
  grep -q "^  ${kv%%=*}: \"${kv#*=}\"" <<<"$configmap" || fail "the ConfigMap does not carry $kv"
done
# The group id is stable: it does not change with the release name and is never
# derived from the pod name or the release.
other="$(helm template another-release "$chart_dir" "${base[@]}" --show-only templates/deployment.yaml)"
for kv in 'OFFER_AVAILABILITY_CONSUMER_GROUP=product-content-offer-availability'; do
  [[ "$(env_value "$other" "${kv%%=*}")" == "${kv#*=}" ]] || fail "${kv%%=*} must not depend on the release name"
done
if grep -E 'name: [A-Z_]*CONSUMER_GROUP$' -A3 <<<"$api_deployment" | grep -qE 'fieldRef|metadata.name|HOSTNAME'; then
  fail "a consumer group id must never come from the pod name"
fi

# DATABASE_URL comes from a Secret; MIGRATIONS_DATABASE_URL is optional.
grep -A4 'name: DATABASE_URL$' <<<"$api_deployment" | grep -q 'secretKeyRef:' || fail "DATABASE_URL must come from a Secret (secretKeyRef)"
grep -A6 'name: MIGRATIONS_DATABASE_URL$' <<<"$api_deployment" | grep -q 'secretKeyRef:' || fail "MIGRATIONS_DATABASE_URL must come from a Secret (secretKeyRef)"
grep -A6 'name: MIGRATIONS_DATABASE_URL$' <<<"$api_deployment" | grep -q 'optional: true' || fail "MIGRATIONS_DATABASE_URL must be optional: true"
grep -A6 'name: MIGRATIONS_DATABASE_URL$' <<<"$api_deployment" | grep -q 'key: MIGRATIONS_DATABASE_URL' \
  || fail "MIGRATIONS_DATABASE_URL must read database.migrationsExistingSecretKey"
existing="$(helm template "$release" "$chart_dir" --set database.existingSecret=my-db "${base[@]:2}" --show-only templates/deployment.yaml)"
grep -A4 'name: DATABASE_URL$' <<<"$existing" | grep -q 'name: my-db' || fail "database.existingSecret must be the DATABASE_URL Secret"
no_secret="$(helm template "$release" "$chart_dir" --set database.existingSecret=my-db "${base[@]:2}")"
if grep -q 'kind: Secret' <<<"$no_secret"; then fail "no Secret may be created when database.existingSecret is set"; fi
helm template "$release" "$chart_dir" "${base[@]}" "${everything[@]}" | grep -q 'kind: Secret' || fail "database.url must create the Secret"

# Pod hardening, probes, the image tag and shutdown room.
for want in 'runAsNonRoot: true' 'readOnlyRootFilesystem: true' 'allowPrivilegeEscalation: false' 'type: RuntimeDefault' 'path: /healthz' 'path: /readyz'; do
  grep -q -- "$want" <<<"$api_deployment" || fail "the api Deployment lacks '$want'"
done
grep -A2 'drop:' <<<"$api_deployment" | grep -q 'ALL' || fail "the api container must drop ALL capabilities"
grep -B1 -A3 'livenessProbe:' <<<"$api_deployment" | grep -q 'livenessProbe' && grep -A3 'livenessProbe:' <<<"$api_deployment" | grep -q '/healthz' \
  || fail "livenessProbe must be /healthz"
grep -A3 'readinessProbe:' <<<"$api_deployment" | grep -q '/readyz' || fail "readinessProbe must be /readyz"
grep -q 'image: "warehouse/product-content:v0.1.0"' <<<"$api_deployment" \
  || fail "an empty image.tag must resolve to v<appVersion>, the tag the release job publishes"
grace="$(awk '/terminationGracePeriodSeconds:/ {print $2; exit}' <<<"$api_deployment")"
# SHUTDOWN_DRAIN_DELAY 5s + HTTP 10s + consumer 10s + relay 10s = 35s.
(( grace > 35 )) || fail "terminationGracePeriodSeconds is $grace; it must exceed the binary's shutdown bounds (35s)"

# No *_MODE or in-memory/permissive wording anywhere in the render.
render_all="$(helm template "$release" "$chart_dir" "${base[@]}" "${everything[@]}")"
if grep -qE '(^|[^A-Z_])[A-Z]+_MODE\b' <<<"$render_all"; then fail "the render carries a *_MODE variable, which this service does not have"; fi
if grep -qiE 'in-memory|silently runs|permissive' <<<"$render_all"$'\n'"$(cat "$chart_dir/templates/NOTES.txt")"; then
  fail "the render or NOTES.txt mentions an in-memory / permissive mode"
fi

# With default values only the api component exists: one Deployment, one Service,
# no frontend. (The optional a2a agent and mcp server have their own blocks below.)
for stray in mcp frontend projector reports analytics a2a; do
  if grep -qE "app.kubernetes.io/component: .*$stray" <<<"$render_all"; then fail "the chart must not render a $stray component"; fi
done
[[ "$(grep -c '^kind: Deployment' <<<"$render_all")" == 1 ]] || fail "exactly one Deployment (the api) must render"
[[ "$(grep -c '^kind: Service$' <<<"$render_all")" == 1 ]] || fail "exactly one Service (the api) must render"
for off in HorizontalPodAutoscaler Ingress HTTPRoute; do
  if grep -q "^kind: $off" <<<"$(helm template "$release" "$chart_dir" "${base[@]}")"; then fail "$off must be off by default"; fi
  grep -q "^kind: $off" <<<"$render_all" || fail "$off must render when enabled"
done

# --- the A2A agent (ADR 0006): read-only, same Postgres, port 8093 ---------------------
render() { helm template "$release" "$chart_dir" "${base[@]}" "$@"; }
render_a2a() { helm template "$release" "$chart_dir" "${base[@]}" --set a2a.enabled=true "$@"; }
a2a_dep="$(render_a2a --show-only templates/a2a-deployment.yaml)"
grep -A4 'name: DATABASE_URL$' <<<"$a2a_dep" | grep -q 'secretKeyRef:' || fail "the a2a DATABASE_URL must come from a Secret"
grep -A6 'name: MIGRATIONS_DATABASE_URL$' <<<"$a2a_dep" | grep -q 'optional: true' || fail "the a2a MIGRATIONS_DATABASE_URL must be optional: true"
[[ "$(env_value "$a2a_dep" A2A_ADDR)" == ":8093" ]] || fail "the a2a agent must listen on :8093 (8080 is the api)"
grep -q 'command: \["/app/a2a"\]' <<<"$a2a_dep" || fail "the a2a Deployment must run /app/a2a"
grep -q 'app.kubernetes.io/component: a2a' <<<"$a2a_dep" || fail "the a2a Deployment must carry component a2a"
# The agent is read-only: no Kafka, no relay, no consumer, and it must not mount
# the api ConfigMap (which carries KAFKA_BROKERS and the consumer group).
if grep -q 'configMapRef:' <<<"$a2a_dep"; then fail "the a2a Deployment must not mount the api ConfigMap"; fi
for absent in KAFKA_BROKERS EVENT_PUBLISHER OFFER_AVAILABILITY_CONSUMER_GROUP OUTBOX_RELAY_INTERVAL OUTBOX_MAX_ATTEMPTS SHUTDOWN_DRAIN_DELAY HTTP_ADDR; do
  if grep -q "name: $absent\$" <<<"$a2a_dep"; then fail "the read-only a2a Deployment must not render $absent"; fi
done
# The Agent Card must advertise a dialable absolute URL: it defaults to the
# release's in-cluster Service DNS (namespace-derived, so pattern-match) and
# stays overridable.
a2a_url="$(env_value "$a2a_dep" A2A_AGENT_URL || true)" # a missing var must reach the fail message below, not abort under set -e
[[ "$a2a_url" =~ ^http://[a-z0-9.-]+-a2a\.[a-z0-9-]+\.svc\.cluster\.local:8093/$ ]] || fail "A2A_AGENT_URL default is not the in-cluster Service DNS: $a2a_url"
a2a_override="$(render_a2a --set a2a.agentUrl=http://gw.example/api/a2a/product-content/ --show-only templates/a2a-deployment.yaml)"
[[ "$(env_value "$a2a_override" A2A_AGENT_URL || true)" == "http://gw.example/api/a2a/product-content/" ]] || fail "a2a.agentUrl does not override A2A_AGENT_URL"
# Every "<VAR> is required" boot error in cmd/a2a is rendered by its Deployment:
# a new mandatory variable fails until the chart carries it. The regex allows
# digits: A2A_AGENT_URL would otherwise be read as A_AGENT_URL.
a2a_vars="$(grep -hoE 'errors.New\("[A-Z][A-Z0-9_]+ is required' "$repo_dir"/cmd/a2a/*.go | sed -E 's/errors.New\("//; s/ is required//' | sort -u)"
[[ "$a2a_vars" == *A2A_AGENT_URL* && "$a2a_vars" == *DATABASE_URL* ]] || fail "the scan of cmd/a2a found '$a2a_vars'; it is looking in the wrong place"
for var in $a2a_vars; do
  grep -q "name: $var\$" <<<"$a2a_dep" || fail "the a2a Deployment does not render $var, which cmd/a2a requires"
done
# Off by default: no a2a resource renders unless asked for; the route needs both switches.
if render | grep -q -- '-a2a'; then fail "an a2a resource rendered with default values"; fi
if render_a2a | grep -q '^kind: HTTPRoute'; then fail "the a2a HTTPRoute rendered without a2a.route.enabled"; fi
if helm template "$release" "$chart_dir" "${base[@]}" --set a2a.route.enabled=true | grep -q -- '-a2a'; then fail "a2a.route.enabled alone must render nothing"; fi
a2a_route="$(render_a2a --set a2a.route.enabled=true --set a2a.route.parentRefs[0].name=gw --set a2a.route.parentRefs[0].namespace=kong --show-only templates/a2a-route.yaml)"
grep -q 'replacePrefixMatch: /$' <<<"$a2a_route" || fail "the a2a route must rewrite its prefix to /"
grep -q 'value: /api/a2a/product-content$' <<<"$a2a_route" || fail "the a2a route must match /api/a2a/product-content"
grep -A1 'backendRefs:' <<<"$a2a_route" | grep -q -- '-a2a$' || fail "the a2a route must back onto the a2a Service"
# The a2a container port must agree with the Service and the probes.
expect_refusal() { # expect_refusal <why> <needle> <helm args...>
  local why="$1" needle="$2" err; shift 2
  if err="$(helm template "$release" "$chart_dir" "$@" 2>&1)"; then
    fail "the chart must refuse to render: $why"
  fi
  grep -qF -- "$needle" <<<"$err" || fail "the refusal for '$why' does not name '$needle':
$(head -n 3 <<<"$err")"
}
expect_refusal "an a2a address off the container port" "a2a.httpAddr" "${base[@]}" --set a2a.enabled=true --set a2a.httpAddr=:9090

# --- the MCP server (ADR 0008): read-only, same Postgres, port 8090 ---------------------
render_mcp() { helm template "$release" "$chart_dir" "${base[@]}" --set mcp.enabled=true "$@"; }
mcp_dep="$(render_mcp --show-only templates/mcp-deployment.yaml)"
grep -A4 'name: DATABASE_URL$' <<<"$mcp_dep" | grep -q 'secretKeyRef:' || fail "the mcp DATABASE_URL must come from a Secret"
grep -A6 'name: MIGRATIONS_DATABASE_URL$' <<<"$mcp_dep" | grep -q 'optional: true' || fail "the mcp MIGRATIONS_DATABASE_URL must be optional: true"
[[ "$(env_value "$mcp_dep" MCP_ADDR)" == ":8090" ]] || fail "the mcp server must listen on :8090 (8080 is the api, 8093 the a2a agent)"
grep -q 'command: \["/app/mcp"\]' <<<"$mcp_dep" || fail "the mcp Deployment must run /app/mcp"
grep -q 'app.kubernetes.io/component: mcp' <<<"$mcp_dep" || fail "the mcp Deployment must carry component mcp"
grep -q 'path: /healthz' <<<"$mcp_dep" || fail "the mcp probes must hit /healthz (cmd/mcp has no /readyz)"
if grep -q 'path: /readyz' <<<"$mcp_dep"; then fail "the mcp Deployment must not probe /readyz: cmd/mcp does not serve it"; fi
# The server is read-only: no Kafka, no relay, no consumer, and it must not mount
# the api ConfigMap (which carries KAFKA_BROKERS and the consumer group).
if grep -q 'configMapRef:' <<<"$mcp_dep"; then fail "the mcp Deployment must not mount the api ConfigMap"; fi
for absent in KAFKA_BROKERS EVENT_PUBLISHER OFFER_AVAILABILITY_CONSUMER_GROUP OUTBOX_RELAY_INTERVAL OUTBOX_MAX_ATTEMPTS SHUTDOWN_DRAIN_DELAY HTTP_ADDR A2A_ADDR A2A_AGENT_URL; do
  if grep -q "name: $absent\$" <<<"$mcp_dep"; then fail "the read-only mcp Deployment must not render $absent"; fi
done
[[ "$(env_value "$mcp_dep" OTEL_SERVICE_NAME)" == "product-content-mcp" ]] || fail "the mcp component must export as <otel.serviceName>-mcp"
[[ "$(env_value "$mcp_dep" SERVICE_VERSION)" == "0.1.0" ]] || fail "the mcp SERVICE_VERSION must default to the image tag / appVersion, like the api"
# Chart vs binary: every variable cmd/mcp reads is rendered and the Deployment
# renders no variable cmd/mcp does not read (no dead keys).
binary_env_of() { # binary_env_of <go files...>
  grep -ohE '(Getenv|getenv|env)\("[A-Z][A-Z0-9_]*"' "$@" | sed -E 's/.*\("//; s/"$//' | sort -u
}
# shellcheck disable=SC2207
mcp_vars=($(binary_env_of "$repo_dir"/cmd/mcp/main.go "$repo_dir"/cmd/mcp/telemetry.go))
(( ${#mcp_vars[@]} >= 6 )) || fail "found only ${#mcp_vars[@]} env names in cmd/mcp; the scan is looking in the wrong place"
mcp_known=" ${mcp_vars[*]} "
for var in "${mcp_vars[@]}"; do
  grep -q "name: $var\$" <<<"$mcp_dep" || fail "the mcp Deployment does not render $var, which cmd/mcp reads"
done
while read -r name; do
  [[ "$mcp_known" == *" $name "* ]] || fail "the mcp Deployment renders $name, which cmd/mcp does not read"
done < <(grep -oE '^ +- name: [A-Z][A-Z0-9_]+$' <<<"$mcp_dep" | awk '{print $3}' | sort -u)

# --- observability: every component exports, and names itself ------------------
obs=(--set a2a.enabled=true --set mcp.enabled=true --set environment=obs-test)
for spec in deployment:product-content mcp-deployment:product-content-mcp a2a-deployment:product-content-a2a; do
  tpl="${spec%%:*}"
  dep="$(render "${obs[@]}" --show-only "templates/$tpl.yaml")"
  [[ "$(env_value "$dep" OTEL_EXPORTER_OTLP_ENDPOINT)" == "otel-collector.observability.svc.cluster.local:4317" ]] || fail "$tpl: OTEL_EXPORTER_OTLP_ENDPOINT missing"
  [[ "$(env_value "$dep" OTEL_SERVICE_NAME)" == "${spec#*:}" ]] || fail "$tpl: OTEL_SERVICE_NAME is not ${spec#*:}"
  [[ "$(env_value "$dep" SERVICE_VERSION)" == "0.1.0" ]] || fail "$tpl: SERVICE_VERSION missing"
  [[ "$(env_value "$dep" ENVIRONMENT)" == "obs-test" ]] || fail "$tpl: ENVIRONMENT (deployment.environment.name) missing"
done
expect_env_refusal="$(render --set 'extraEnv[0].name=ENVIRONMENT' --set 'extraEnv[0].value=x' 2>&1 || true)"
grep -q 'extraEnv sets ENVIRONMENT' <<<"$expect_env_refusal" || fail "ENVIRONMENT through extraEnv must be refused"
# The Service is ClusterIP and selects the mcp component only.
mcp_svc="$(render_mcp --show-only templates/mcp-service.yaml)"
grep -q 'type: ClusterIP' <<<"$mcp_svc" || fail "the mcp Service must stay ClusterIP"
grep -q 'app.kubernetes.io/component: mcp' <<<"$mcp_svc" || fail "the mcp Service must select component=mcp"
# Off by default: no mcp resource renders unless asked for; the route needs both switches.
if render | grep -q -- '-mcp'; then fail "an mcp resource rendered with default values"; fi
if render_mcp | grep -q '^kind: HTTPRoute'; then fail "the mcp HTTPRoute rendered without mcp.route.enabled"; fi
if helm template "$release" "$chart_dir" "${base[@]}" --set mcp.route.enabled=true | grep -q -- '-mcp'; then fail "mcp.route.enabled alone must render nothing"; fi
mcp_route="$(render_mcp --set mcp.route.enabled=true --set mcp.route.parentRefs[0].name=gw --set mcp.route.parentRefs[0].namespace=kong --show-only templates/mcp-route.yaml)"
grep -q 'replacePrefixMatch: /mcp$' <<<"$mcp_route" || fail "the mcp route must rewrite its prefix to /mcp"
grep -q 'value: /api/mcp/product-content$' <<<"$mcp_route" || fail "the mcp route must match /api/mcp/product-content"
grep -A1 'backendRefs:' <<<"$mcp_route" | grep -q -- '-mcp$' || fail "the mcp route must back onto the mcp Service"
# The refusals: the mcp address must agree with its container port, and mcp.extraEnv
# may not bring back a *_MODE, a Kafka / relay / consumer variable or a chart-owned one.
expect_refusal "an mcp address off the container port" "mcp.httpAddr" "${base[@]}" --set mcp.enabled=true --set mcp.httpAddr=:9090
expect_refusal "a *_MODE through mcp.extraEnv" "mcp.extraEnv sets CACHE_MODE" "${base[@]}" --set mcp.enabled=true --set 'mcp.extraEnv[0].name=CACHE_MODE' --set 'mcp.extraEnv[0].value=x'
expect_refusal "KAFKA_BROKERS through mcp.extraEnv" "mcp.extraEnv sets KAFKA_BROKERS" "${base[@]}" --set mcp.enabled=true --set 'mcp.extraEnv[0].name=KAFKA_BROKERS' --set 'mcp.extraEnv[0].value=x:9092'
expect_refusal "an outbox variable through mcp.extraEnv" "mcp.extraEnv sets OUTBOX_RELAY_INTERVAL" "${base[@]}" --set mcp.enabled=true --set 'mcp.extraEnv[0].name=OUTBOX_RELAY_INTERVAL' --set 'mcp.extraEnv[0].value=1s'
expect_refusal "a consumer group through mcp.extraEnv" "mcp.extraEnv sets OFFER_AVAILABILITY_CONSUMER_GROUP" "${base[@]}" --set mcp.enabled=true --set 'mcp.extraEnv[0].name=OFFER_AVAILABILITY_CONSUMER_GROUP' --set 'mcp.extraEnv[0].value=x'
expect_refusal "a chart-owned variable through mcp.extraEnv" "mcp.extraEnv sets DATABASE_URL" "${base[@]}" --set mcp.enabled=true --set 'mcp.extraEnv[0].name=DATABASE_URL' --set 'mcp.extraEnv[0].value=x'

# --- refusals: the mandatory values name themselves ---------------------------------
# args that satisfy everything except the one value a case removes.
mandatory_except() { # mandatory_except <database|kafka|<group key>>
  local skip="$1" out=()
  [[ "$skip" == database ]] || out+=(--set database.url=postgres://u@h/db)
  [[ "$skip" == kafka ]] || out+=(--set kafka.brokers=k:9092)
  for g in "${groups[@]}"; do
    [[ "${g%%:*}" == "$skip" ]] || out+=(--set "config.${g%%:*}=${g#*:}")
  done
  printf '%s\n' "${out[@]}"
}
refusal_without() { # refusal_without <value to leave out> <needle>
  local args=()
  while IFS= read -r line; do args+=("$line"); done < <(mandatory_except "$1")
  expect_refusal "no $1" "$2" "${args[@]}"
}
refusal_without database "database.url or database.existingSecret"
refusal_without kafka "kafka.brokers"
for g in "${groups[@]}"; do refusal_without "${g%%:*}" "config.${g%%:*}"; done
expect_refusal "a *_MODE through extraEnv" "_MODE" "${base[@]}" --set 'extraEnv[0].name=CACHE_MODE' --set 'extraEnv[0].value=permissive'
expect_refusal "a *_MODE through extraEnv (off)" "_MODE" "${base[@]}" --set 'extraEnv[0].name=DEMAND_MODE' --set 'extraEnv[0].value=off'
expect_refusal "a consumer group through extraEnv" "OFFER_AVAILABILITY_CONSUMER_GROUP" "${base[@]}" --set 'extraEnv[0].name=OFFER_AVAILABILITY_CONSUMER_GROUP' --set 'extraEnv[0].value=x'
expect_refusal "a chart-owned variable through extraEnv" "DATABASE_URL" "${base[@]}" --set 'extraEnv[0].name=DATABASE_URL' --set 'extraEnv[0].value=x'
expect_refusal "a grace period under the shutdown bounds" "terminationGracePeriodSeconds" "${base[@]}" --set terminationGracePeriodSeconds=30
expect_refusal "a grace period equal to the shutdown bounds" "must exceed 35" "${base[@]}" --set terminationGracePeriodSeconds=35
expect_refusal "no grace period" "terminationGracePeriodSeconds" "${base[@]}" --set terminationGracePeriodSeconds=0
helm template "$release" "$chart_dir" "${base[@]}" --set terminationGracePeriodSeconds=36 >/dev/null \
  || fail "a 36s grace period (just above the 35s bounds) must still render"
# A longer drain delay raises the bar by the same amount.
expect_refusal "a 30s drain delay with the default grace period" "must exceed 60" "${base[@]}" --set config.shutdownDrainDelay=30s
helm template "$release" "$chart_dir" "${base[@]}" --set config.shutdownDrainDelay=30s --set terminationGracePeriodSeconds=61 >/dev/null \
  || fail "a 30s drain delay with a 61s grace period must render"
expect_refusal "a drain delay the chart cannot size" "config.shutdownDrainDelay" "${base[@]}" --set config.shutdownDrainDelay=soon
expect_refusal "an http address off the container port" "config.httpAddr" "${base[@]}" --set config.httpAddr=:9090

# The full render (ct lint's all-components values file) carries every optional
# template together, still exactly one Deployment and one Service.
together="$(helm template "$release" "$chart_dir" -f "$chart_dir/ci/all-components-values.yaml")"
grep -q 'app.kubernetes.io/component: api$' <<<"$together" || fail "the full render lacks the api component"
grep -q 'app.kubernetes.io/component: a2a$' <<<"$together" || fail "the full render lacks the a2a component"
grep -q 'app.kubernetes.io/component: mcp$' <<<"$together" || fail "the full render lacks the mcp component"
[[ "$(grep -c '^kind: Deployment' <<<"$together")" == 3 ]] || fail "the full render must carry exactly the api, a2a and mcp Deployments"
[[ "$(grep -c '^kind: Service$' <<<"$together")" == 3 ]] || fail "the full render must carry exactly the api, a2a and mcp Services"
[[ "$(grep -c '^kind: HTTPRoute' <<<"$together")" == 3 ]] || fail "the full render must carry the api, a2a and mcp HTTPRoutes"
grep -A1 'backendRefs:' <<<"$together" | grep -q -- '-a2a$' || fail "the full render: no HTTPRoute backs onto the a2a Service"
grep -A1 'backendRefs:' <<<"$together" | grep -q -- '-mcp$' || fail "the full render: no HTTPRoute backs onto the mcp Service"

echo "PASS: product-content chart render assertions"
