console_spice_handoff() (
  set -euo pipefail
  umask 077
  local_dir=$(mktemp -d)
  key=
  cleanup_spice() {
    [[ -z $key ]] || admin token revoke "$key" >/dev/null || true
    rm -rf -- "$local_dir"
  }
  trap cleanup_spice EXIT
  [[ ( $CONSOLE_ORIGIN == https://127.0.0.1:38080 || $CONSOLE_ORIGIN == 'https://[::1]:38080' ) && $(virsh domstate "$CONSOLE_SIBLING") == 'shut off' ]]
  export CONSOLE_DOMAIN_NAME=cli-console-sibling
  [[ $(virsh domuuid "$CONSOLE_DOMAIN_NAME") == "$CONSOLE_SIBLING" ]]
  virsh start "$CONSOLE_SIBLING" >/dev/null
  [[ $(virsh domstate "$CONSOLE_SIBLING") == running ]]
  key=$(admin token issue --out "$local_dir/token" --label console-spice-one --actions vm.console.open --targets "vm:$CONSOLE_SIBLING")
  input=$(jq -nc --arg id "$CONSOLE_SIBLING" --arg h "${CONSOLE_ORIGIN#https://}" '{target:$id,webui_host:$h}')
  "$CONSOLE_CLI" --json --server "$CONSOLE_AGENT" --token-file "$local_dir/token" call vm.console.open \
     --input "$input" --apply >"$local_dir/receipt" 2>"$local_dir/request-id"
  jq -e --arg id "$CONSOLE_SIBLING" '.action=="vm.console.open" and .status=="succeeded" and .targets==["vm:"+$id] and
     .results[0].evidence.ref==$id and .results[0].evidence.values.authentication=="webui_session" and
     .results[0].evidence.values.protocol=="spice"' "$local_dir/receipt" >/dev/null
  virsh screenshot "$CONSOLE_SIBLING" "$local_dir/target.image" >/dev/null
  NODE_EXTRA_CA_CERTS="$CONSOLE_CA" /usr/local/bin/node "$CONSOLE_ASSETS/spice-link.cjs" \
     "$local_dir/receipt" "$CONSOLE_SIBLING" "$local_dir/target.image"
  echo "PASS authenticated stock SPICE page and protocol link for $CONSOLE_SIBLING"
)
