#!/data/data/com.termux/files/usr/bin/bash

OC2A_ROOT="${OPENCRABS2API_ROOT:-$HOME/opencrabs2api}"
OC2A_BIN="$OC2A_ROOT/bin/opencrabs2api"
OC2A_CONFIG_DIR="${OPENCRABS2API_CONFIG_DIR:-$HOME/.config/opencrabs2api}"
OC2A_CONFIG_FILE="${OPENCRABS2API_CONFIG:-$OC2A_ROOT/config.json}"
OC2A_STATE_DIR="${OPENCRABS2API_STATE_DIR:-$OC2A_ROOT/state}"
OC2A_LOG_FILE="$OC2A_STATE_DIR/server.log"
OC2A_PID_FILE="$OC2A_STATE_DIR/server.pid"
OC2A_PORT="8088"
OC2A_BASE_URL="http://127.0.0.1:$OC2A_PORT"

oc2a_find_pid() {
  local pid=""
  if [[ -f "$OC2A_PID_FILE" ]]; then
    pid="$(tr -cd '0-9' <"$OC2A_PID_FILE" 2>/dev/null || true)"
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
      local cmdline=""
      cmdline="$(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null || true)"
      if [[ "$cmdline" == *"opencrabs2api"* ]]; then
        printf '%s\n' "$pid"
        return
      fi
    fi
  fi

  local proc=""
  local cmdline=""
  for proc in /proc/[0-9]*; do
    [[ -f "$proc/cmdline" ]] || continue
    cmdline="$(tr '\0' ' ' <"$proc/cmdline" 2>/dev/null || true)"
    if [[ "$cmdline" == *"/opencrabs2api"* && "$cmdline" != *"ssh"* && "$cmdline" != *"bash"* ]]; then
      basename "$proc"
      return
    fi
  done
}

oc2a_lan_ip() {
  ip -o -4 addr show scope global 2>/dev/null |
    awk '$2 != "lo" {split($4, a, "/"); print a[1]; exit}'
}
export SSL_CERT_FILE=${SSL_CERT_FILE:-/data/data/com.termux/files/usr/etc/tls/cert.pem}
export SSL_CERT_DIR=${SSL_CERT_DIR:-/system/etc/security/cacerts}
