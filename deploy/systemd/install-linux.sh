#!/usr/bin/env bash
set -euo pipefail

if [[ "${EUID}" -ne 0 ]]; then
  echo "run as root: sudo bash ./install-linux.sh" >&2
  exit 1
fi

worker_user="codex-feishu-worker"
worker_group="codex-feishu-worker"
gateway_user="codex-feishu-gateway"
gateway_group="codex-feishu-gateway"
ipc_group="codex-feishu-ipc"
config_dir="/etc/codex-feishu-bridge"
state_dir="/var/lib/codex-feishu-worker"
codex_home="${state_dir}/codex-home"
workspace_root="/srv/codex-workspaces"
script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"

validate_env_file() {
  local file="$1"
  local role="$2"
  awk -v role="${role}" '
    /^[[:space:]]*($|#)/ { next }
    {
      separator = index($0, "=")
      if (separator <= 1) {
        print "invalid environment line in " FILENAME ": " $0 > "/dev/stderr"
        exit 1
      }
      name = substr($0, 1, separator - 1)
      if (name !~ /^[A-Za-z_][A-Za-z0-9_]*$/ || seen[name]++) {
        print "invalid or duplicate environment variable " name " in " FILENAME > "/dev/stderr"
        exit 1
      }
      upper_name = toupper(name)
      if (role == "worker" && (upper_name ~ /^FEISHU_/ || upper_name == "CODEX_HOME" || upper_name == "CFB_PIPE_SDDL")) {
        print "reserved Worker variable " name " in " FILENAME > "/dev/stderr"
        exit 1
      }
      if (role == "gateway" && name != "FEISHU_APP_ID" && name != "FEISHU_APP_SECRET" && name != "CFB_IPC_SECRET") {
        print "unexpected Gateway variable " name " in " FILENAME > "/dev/stderr"
        exit 1
      }
    }
  ' "${file}"
}

create_service_account() {
  local user="$1"
  local group="$2"
  getent group "${group}" >/dev/null 2>&1 || groupadd --system "${group}"
  if ! id -u "${user}" >/dev/null 2>&1; then
    useradd --system --gid "${group}" --home-dir /nonexistent --no-create-home --shell /usr/sbin/nologin "${user}"
  fi
  if [[ "$(id -gn "${user}")" != "${group}" ]]; then
    echo "refusing install: ${user} must use ${group} as its primary group" >&2
    exit 1
  fi
  local passwd_entry account_home account_shell
  passwd_entry="$(getent passwd "${user}")"
  account_home="$(printf '%s' "${passwd_entry}" | cut -d: -f6)"
  account_shell="$(printf '%s' "${passwd_entry}" | cut -d: -f7)"
  if [[ "${account_home}" != "/nonexistent" || "${account_shell}" != "/usr/sbin/nologin" ]]; then
    echo "refusing install: ${user} must use /nonexistent and /usr/sbin/nologin" >&2
    exit 1
  fi
  usermod -a -G "${ipc_group}" "${user}"
  local primary_gid ipc_gid group_id group_name
  primary_gid="$(id -g "${user}")"
  ipc_gid="$(getent group "${ipc_group}" | cut -d: -f3)"
  for group_id in $(id -G "${user}"); do
    if [[ "${group_id}" == "${primary_gid}" || "${group_id}" == "${ipc_gid}" ]]; then
      continue
    fi
    group_name="$(getent group "${group_id}" | cut -d: -f1)"
    echo "refusing install: ${user} has unsafe supplementary group ${group_name:-${group_id}}" >&2
    exit 1
  done
}

getent group "${ipc_group}" >/dev/null 2>&1 || groupadd --system "${ipc_group}"
create_service_account "${worker_user}" "${worker_group}"
create_service_account "${gateway_user}" "${gateway_group}"

if systemctl is-active --quiet codex-feishu-bridge.service 2>/dev/null; then
  echo "refusing install: stop the legacy codex-feishu-bridge.service before upgrading" >&2
  exit 1
fi

install -m 0755 "${script_dir}/codex-feishu-worker" /usr/local/bin/codex-feishu-worker
install -m 0755 "${script_dir}/codex-feishu-gateway" /usr/local/bin/codex-feishu-gateway
install -d -m 0750 -o root -g "${ipc_group}" "${config_dir}"
install -d -m 0700 -o "${worker_user}" -g "${worker_group}" "${state_dir}"
install -d -m 0700 -o "${worker_user}" -g "${worker_group}" "${codex_home}"
install -d -m 0750 -o "${worker_user}" -g "${worker_group}" "${workspace_root}"

if [[ ! -e "${config_dir}/worker.json" ]]; then
  install -m 0640 -o root -g "${worker_group}" "${script_dir}/worker.example.json" "${config_dir}/worker.json"
fi
chown root:"${worker_group}" "${config_dir}/worker.json"
chmod 0640 "${config_dir}/worker.json"

gateway_env="${config_dir}/gateway.env"
worker_env="${config_dir}/worker.env"
if [[ -e "${gateway_env}" || -e "${worker_env}" ]]; then
  if [[ ! -e "${gateway_env}" || ! -e "${worker_env}" ]]; then
    echo "refusing install: gateway.env and worker.env must either both exist or both be absent" >&2
    exit 1
  fi
  gateway_secret="$(sed -n 's/^CFB_IPC_SECRET=//p' "${gateway_env}" | head -n1)"
  worker_secret="$(sed -n 's/^CFB_IPC_SECRET=//p' "${worker_env}" | head -n1)"
  if [[ ${#gateway_secret} -lt 32 || "${gateway_secret}" != "${worker_secret}" ]]; then
    echo "refusing install: gateway.env and worker.env require the same CFB_IPC_SECRET of at least 32 bytes" >&2
    exit 1
  fi
else
  ipc_secret="$(od -An -N48 -tx1 /dev/urandom | tr -d ' \n')"
  printf 'FEISHU_APP_ID=\nFEISHU_APP_SECRET=\nCFB_IPC_SECRET=%s\n' "${ipc_secret}" >"${gateway_env}"
  printf 'CFB_IPC_SECRET=%s\n' "${ipc_secret}" >"${worker_env}"
fi
validate_env_file "${worker_env}" worker
validate_env_file "${gateway_env}" gateway
chown root:root "${gateway_env}" "${worker_env}"
chmod 0600 "${gateway_env}" "${worker_env}"

install -m 0644 "${script_dir}/codex-feishu-worker.service" /etc/systemd/system/codex-feishu-worker.service
install -m 0644 "${script_dir}/codex-feishu-gateway.service" /etc/systemd/system/codex-feishu-gateway.service
systemctl daemon-reload

echo "Installed Gateway/Worker with separate OS accounts and authenticated Unix socket IPC."
echo "Edit ${config_dir}/worker.json and ${gateway_env}, configure Codex for ${worker_user}, then run:"
echo "  systemctl enable --now codex-feishu-worker.service codex-feishu-gateway.service"
