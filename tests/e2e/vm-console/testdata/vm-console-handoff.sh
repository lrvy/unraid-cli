# Sourced only in a throwaway VM or the installed fixture's isolated mount/PID/network namespaces.
# The caller starts the private WebGUI and Agent, and owns the running test domain.
console_handoff() (
  set -euo pipefail
  umask 077
  local_dir=$(mktemp -d)
  paused=no
  token_id=
  cleanup_console() {
    if [[ $paused == yes ]]; then virsh resume "$CONSOLE_TARGET" >/dev/null || true; fi
    if [[ -n $token_id ]]; then admin token revoke "$token_id" >/dev/null || true; fi
    rm -rf -- "$local_dir"
  }
  trap cleanup_console EXIT
  : "${CONSOLE_TARGET:?}" "${CONSOLE_SIBLING:?}" "${CONSOLE_DOMAIN_NAME:?}"
  : "${CONSOLE_ORIGIN:?}" "${CONSOLE_COOKIES:?}" "${CONSOLE_CA:?}" "${CONSOLE_ASSETS:?}"
  [[ ( $CONSOLE_ORIGIN == https://127.0.0.1:38080 || $CONSOLE_ORIGIN == 'https://[::1]:38080' ) && $CONSOLE_TARGET != "$CONSOLE_SIBLING" ]]
  [[ $(virsh domuuid "$CONSOLE_DOMAIN_NAME") == "$CONSOLE_TARGET" ]]
  [[ $(virsh domstate "$CONSOLE_TARGET") == running ]]
  authority=${CONSOLE_ORIGIN#https://}
  target_key="vm:$CONSOLE_TARGET"
  token_id=$(admin token issue --out "$local_dir/token" --label console-one-domain \
    --actions vm.console.open --targets "$target_key")
  scoped_console() {
    "$CONSOLE_CLI" --json --server "$CONSOLE_AGENT" --token-file "$local_dir/token" "$@"
  }
  input=$(jq -nc --arg t "$CONSOLE_TARGET" --arg h "$authority" '{target:$t,webui_host:$h}')
  other=$(jq -nc --arg t "$CONSOLE_SIBLING" --arg h "$authority" '{target:$t,webui_host:$h}')
  if scoped_console plan vm.console.open --input "$other" >"$local_dir/denied" 2>"$local_dir/error"; then
    denied=0
  else
    denied=$?
  fi
  [[ $denied == 2 && ! -s $local_dir/denied ]]
  grep -Fxq 'agent returned HTTP 403' "$local_dir/error"
  scoped_console plan vm.console.open --input "$input" >"$local_dir/plan"
  jq -e --arg k "$target_key" '.action=="vm.console.open" and .backend=="local" and .targets==[$k]' "$local_dir/plan" >/dev/null
  plan_id=$(jq -er .id "$local_dir/plan")
  if scoped_console call vm.console.open --input "$other" --apply --plan "$plan_id" >"$local_dir/denied" 2>"$local_dir/error"; then
    denied=0
  else
    denied=$?
  fi
  [[ $denied == 2 && ! -s $local_dir/denied ]]
  grep -Fxq 'agent returned HTTP 403' "$local_dir/error"
  scoped_console call vm.console.open --input "$input" --apply --plan "$plan_id" >"$local_dir/receipt" 2>"$local_dir/request-id"
  jq -e --arg k "$target_key" --arg id "$CONSOLE_TARGET" '
    .status=="succeeded" and .action=="vm.console.open" and .targets==[$k] and
    (.results|length)==1 and .results[0].target==$k and .results[0].status=="succeeded" and
    .results[0].evidence.ref==$id and .results[0].evidence.values.authentication=="webui_session" and
    .results[0].evidence.values.protocol=="vnc"' "$local_dir/receipt" >/dev/null
  echo "PASS CLI console scope allows $CONSOLE_TARGET and denies sibling plan and apply"

  virsh dumpxml "$CONSOLE_TARGET" >"$local_dir/active.xml"
  [[ $(xmllint --xpath 'string(/domain/uuid)' "$local_dir/active.xml") == "$CONSOLE_TARGET" ]]
  export CONSOLE_WEBSOCKET
  CONSOLE_WEBSOCKET=$(xmllint --xpath 'string(/domain/devices/graphics[@type="vnc"]/@websocket)' "$local_dir/active.xml")
  [[ $CONSOLE_WEBSOCKET =~ ^[0-9]+$ && $CONSOLE_WEBSOCKET -gt 0 && $CONSOLE_WEBSOCKET -lt 65536 ]]
  printf 'CONSOLE_VNC_ROUTE webui=%s target=%s qemu_websocket=%s\n' "$authority" "$CONSOLE_TARGET" "$CONSOLE_WEBSOCKET"
  # Freeze this test domain after the CLI has independently confirmed it was running.
  # This keeps firmware timers from changing the image between the two readbacks.
  virsh suspend "$CONSOLE_TARGET" >/dev/null
  paused=yes
  [[ $(virsh domstate "$CONSOLE_TARGET") == paused ]]
  virsh screenshot "$CONSOLE_TARGET" "$local_dir/target.ppm" --screen 0 >/dev/null
  [[ -s $local_dir/target.ppm ]]
  NODE_EXTRA_CA_CERTS="$CONSOLE_CA" /usr/local/bin/node "$CONSOLE_ASSETS/read-frame.cjs" \
    "$CONSOLE_ORIGIN" "$local_dir/receipt" "$CONSOLE_COOKIES" "$CONSOLE_TARGET" "$local_dir/target.ppm"
  if [[ -n ${CONSOLE_INSTALLED_EXCHANGE:-} ]]; then
    [[ $CONSOLE_INSTALLED_EXCHANGE =~ ^/run/console-private\.[[:alnum:]]{8}/exchange$ &&
       -f $CONSOLE_INSTALLED_EXCHANGE/ready && ! -e $CONSOLE_INSTALLED_EXCHANGE/browser-request ]]
    install -m 0600 -- "$local_dir/target.ppm" "$CONSOLE_INSTALLED_EXCHANGE/target.ppm"
    jq -er '.results[0].evidence.values.webui_path' "$local_dir/receipt" >"$CONSOLE_INSTALLED_EXCHANGE/request.tmp"
    mv "$CONSOLE_INSTALLED_EXCHANGE/request.tmp" "$CONSOLE_INSTALLED_EXCHANGE/browser-request"
    for _ in {1..2400}; do
      [[ ! -f $CONSOLE_INSTALLED_EXCHANGE/browser-ok ]] || break
      kill -0 "$CONSOLE_WEBGUI_SUPERVISOR" 2>/dev/null || exit 1
      sleep .1
    done
    [[ -f $CONSOLE_INSTALLED_EXCHANGE/browser-ok ]]
  elif [[ ${CONSOLE_BROWSER_E2E:-0} == 1 ]]; then
    export CONSOLE_PATH CONSOLE_PPM="$local_dir/target.ppm"
    CONSOLE_PATH=$(jq -er '.results[0].evidence.values.webui_path' "$local_dir/receipt")
    /bin/bash "$CONSOLE_ASSETS/run-browser.sh"
  fi
  virsh resume "$CONSOLE_TARGET" >/dev/null
  paused=no
  [[ $(virsh domstate "$CONSOLE_TARGET") == running ]]
)
