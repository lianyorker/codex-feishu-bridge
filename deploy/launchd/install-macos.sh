#!/bin/bash
set -euo pipefail

if [[ "${EUID}" -ne 0 ]]; then
  echo "run as root: sudo bash ./install-macos.sh" >&2
  exit 1
fi

worker_user="_codex_feishu_worker"
worker_group="_codex_feishu_worker"
gateway_user="_codex_feishu_gateway"
gateway_group="_codex_feishu_gateway"
ipc_group="_codex_feishu_ipc"
worker_label="com.cinlan.codex-feishu-worker"
gateway_label="com.cinlan.codex-feishu-gateway"
legacy_label="com.cinlan.codex-feishu-bridge"
install_dir="/usr/local/libexec/codex-feishu-bridge"
config_dir="/Library/Application Support/CodexFeishuBridge"
worker_root="/Library/Application Support/CodexFeishuWorker"
workspace_root="/Users/Shared/CodexWorkspaces"
ipc_dir="/Library/Application Support/CodexFeishuIPC"
launchd_dir="/Library/LaunchDaemons"
script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"

record_id() {
  local record_path="$1"
  local attribute="$2"
  /usr/bin/dscl . -read "${record_path}" "${attribute}" | /usr/bin/awk '{print $2}'
}

allocate_id() {
  local records="$1"
  local attribute="$2"
  local candidate
  for ((candidate = 499; candidate >= 400; candidate--)); do
    if ! /usr/bin/dscl . -list "${records}" "${attribute}" | /usr/bin/awk -v wanted="${candidate}" '$NF == wanted { found = 1 } END { exit(found ? 0 : 1) }'; then
      printf '%s\n' "${candidate}"
      return
    fi
  done
  echo "no free system account ID in range 400-499" >&2
  exit 1
}

ensure_group() {
  local name="$1"
  local gid
  if /usr/bin/dscl . -read "/Groups/${name}" >/dev/null 2>&1; then
    gid="$(record_id "/Groups/${name}" PrimaryGroupID)"
  else
    gid="$(allocate_id /Groups PrimaryGroupID)"
    /usr/bin/dscl . -create "/Groups/${name}"
    /usr/bin/dscl . -create "/Groups/${name}" PrimaryGroupID "${gid}"
    /usr/bin/dscl . -create "/Groups/${name}" RealName "Codex Feishu Bridge service group"
  fi
  if ((gid < 400 || gid > 499)); then
    echo "refusing install: ${name} must use a system GID in range 400-499" >&2
    exit 1
  fi
  printf '%s\n' "${gid}"
}

ensure_user() {
  local name="$1"
  local primary_gid="$2"
  if /usr/bin/dscl . -read "/Users/${name}" >/dev/null 2>&1; then
    local existing_gid uid account_home account_shell hidden
    existing_gid="$(record_id "/Users/${name}" PrimaryGroupID)"
    if [[ "${existing_gid}" != "${primary_gid}" ]]; then
      echo "refusing install: ${name} has unexpected primary group ${existing_gid}" >&2
      exit 1
    fi
    uid="$(record_id "/Users/${name}" UniqueID)"
    account_home="$(record_id "/Users/${name}" NFSHomeDirectory)"
    account_shell="$(record_id "/Users/${name}" UserShell)"
    hidden="$(record_id "/Users/${name}" IsHidden)"
    if ((uid < 400 || uid > 499)) || [[ "${account_home}" != "/var/empty" || "${account_shell}" != "/usr/bin/false" || "${hidden}" != "1" ]]; then
      echo "refusing install: ${name} is not a locked hidden system account" >&2
      exit 1
    fi
  else
    local uid
    uid="$(allocate_id /Users UniqueID)"
    /usr/bin/dscl . -create "/Users/${name}"
    /usr/bin/dscl . -create "/Users/${name}" UniqueID "${uid}"
    /usr/bin/dscl . -create "/Users/${name}" PrimaryGroupID "${primary_gid}"
    /usr/bin/dscl . -create "/Users/${name}" NFSHomeDirectory /var/empty
    /usr/bin/dscl . -create "/Users/${name}" UserShell /usr/bin/false
    /usr/bin/dscl . -create "/Users/${name}" IsHidden 1
    /usr/bin/dscl . -create "/Users/${name}" Password '*'
    /usr/bin/dscl . -create "/Users/${name}" RealName "Codex Feishu Bridge service account"
  fi
  /usr/sbin/dseditgroup -o edit -a "${name}" -t user "${ipc_group}"
  local groups forbidden
  groups="$(/usr/bin/id -Gn "${name}")"
  for forbidden in admin wheel staff _developer; do
    if [[ " ${groups} " == *" ${forbidden} "* ]]; then
      echo "refusing install: ${name} belongs to privileged group ${forbidden}" >&2
      exit 1
    fi
  done
}

load_environment_files() {
  worker_secret=""
  gateway_secret=""
  feishu_app_id=""
  feishu_app_secret=""
  worker_secret_seen=0
  gateway_secret_seen=0
  feishu_app_id_seen=0
  feishu_app_secret_seen=0
  worker_extra_keys=()
  worker_extra_values=()
  local file role line key value upper_key existing index escaped_key escaped_value
  for role in worker gateway; do
    file="${config_dir}/${role}.env"
    while IFS= read -r line || [[ -n "${line}" ]]; do
      line="${line%$'\r'}"
      [[ -z "${line}" || "${line}" == \#* ]] && continue
      if [[ "${line}" != *=* ]]; then
        echo "invalid environment line in ${file}: ${line}" >&2
        exit 1
      fi
      key="${line%%=*}"
      value="${line#*=}"
      case "${role}:${key}" in
        worker:CFB_IPC_SECRET)
          [[ ${worker_secret_seen} -eq 0 ]] || { echo "duplicate CFB_IPC_SECRET in ${file}" >&2; exit 1; }
          worker_secret_seen=1
          worker_secret="${value}"
          ;;
        gateway:CFB_IPC_SECRET)
          [[ ${gateway_secret_seen} -eq 0 ]] || { echo "duplicate CFB_IPC_SECRET in ${file}" >&2; exit 1; }
          gateway_secret_seen=1
          gateway_secret="${value}"
          ;;
        gateway:FEISHU_APP_ID)
          [[ ${feishu_app_id_seen} -eq 0 ]] || { echo "duplicate FEISHU_APP_ID in ${file}" >&2; exit 1; }
          feishu_app_id_seen=1
          feishu_app_id="${value}"
          ;;
        gateway:FEISHU_APP_SECRET)
          [[ ${feishu_app_secret_seen} -eq 0 ]] || { echo "duplicate FEISHU_APP_SECRET in ${file}" >&2; exit 1; }
          feishu_app_secret_seen=1
          feishu_app_secret="${value}"
          ;;
        worker:*)
          if [[ ! "${key}" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]]; then
            echo "invalid environment variable name ${key} in ${file}" >&2
            exit 1
          fi
          upper_key="$(printf '%s' "${key}" | /usr/bin/tr '[:lower:]' '[:upper:]')"
          case "${upper_key}" in
            FEISHU_*|CODEX_HOME|CFB_PIPE_SDDL|HOME|PATH)
              echo "reserved Worker variable ${key} in ${file}" >&2
              exit 1
              ;;
          esac
          for existing in "${worker_extra_keys[@]-}"; do
            [[ "${existing}" != "${key}" ]] || { echo "duplicate ${key} in ${file}" >&2; exit 1; }
          done
          worker_extra_keys+=("${key}")
          worker_extra_values+=("${value}")
          ;;
        *)
          echo "unexpected variable ${key} in ${file}" >&2
          exit 1
          ;;
      esac
    done <"${file}"
  done
  if [[ ${#worker_secret} -lt 32 || "${worker_secret}" != "${gateway_secret}" ]]; then
    echo "gateway.env and worker.env require the same CFB_IPC_SECRET of at least 32 bytes" >&2
    exit 1
  fi
  worker_extra_environment=""
  for ((index = 0; index < ${#worker_extra_keys[@]}; index++)); do
    escaped_key="$(xml_escape "${worker_extra_keys[index]}")"
    escaped_value="$(xml_escape "${worker_extra_values[index]}")"
    worker_extra_environment="${worker_extra_environment}        <key>${escaped_key}</key>
        <string>${escaped_value}</string>
"
  done
}

xml_escape() {
  printf '%s' "$1" | /usr/bin/sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g' -e 's/"/\&quot;/g' -e "s/'/\&apos;/g"
}

render_plist() {
  local source="$1"
  local destination="$2"
  local content escaped_ipc escaped_id escaped_app_secret
  content="$(<"${source}")"
  escaped_ipc="$(xml_escape "${worker_secret}")"
  escaped_id="$(xml_escape "${feishu_app_id}")"
  escaped_app_secret="$(xml_escape "${feishu_app_secret}")"
  content="${content//__CFB_IPC_SECRET__/${escaped_ipc}}"
  content="${content//__WORKER_EXTRA_ENVIRONMENT__/${worker_extra_environment}}"
  content="${content//__FEISHU_APP_ID__/${escaped_id}}"
  content="${content//__FEISHU_APP_SECRET__/${escaped_app_secret}}"
  printf '%s\n' "${content}" >"${destination}"
  /usr/sbin/chown root:wheel "${destination}"
  /bin/chmod 0600 "${destination}"
  /usr/bin/plutil -lint "${destination}" >/dev/null
}

worker_gid="$(ensure_group "${worker_group}")"
gateway_gid="$(ensure_group "${gateway_group}")"
ensure_group "${ipc_group}" >/dev/null
ensure_user "${worker_user}" "${worker_gid}"
ensure_user "${gateway_user}" "${gateway_gid}"

if /bin/launchctl print "system/${legacy_label}" >/dev/null 2>&1; then
  echo "refusing install: unload the legacy ${legacy_label} LaunchDaemon before upgrading" >&2
  exit 1
fi

/usr/bin/install -d -m 0755 -o root -g wheel "${install_dir}"
/usr/bin/install -m 0755 -o root -g wheel "${script_dir}/codex-feishu-worker" "${install_dir}/codex-feishu-worker"
/usr/bin/install -m 0755 -o root -g wheel "${script_dir}/codex-feishu-gateway" "${install_dir}/codex-feishu-gateway"
/usr/bin/install -d -m 0750 -o root -g "${worker_group}" "${config_dir}"
/usr/bin/install -d -m 0700 -o "${worker_user}" -g "${worker_group}" "${worker_root}"
/usr/bin/install -d -m 0700 -o "${worker_user}" -g "${worker_group}" "${worker_root}/data" "${worker_root}/codex-home"
/usr/bin/install -d -m 0750 -o "${worker_user}" -g "${worker_group}" "${workspace_root}"
/usr/bin/install -d -m 2750 -o "${worker_user}" -g "${ipc_group}" "${ipc_dir}"

worker_config="${config_dir}/worker.json"
worker_env="${config_dir}/worker.env"
gateway_env="${config_dir}/gateway.env"
if [[ ! -e "${worker_config}" ]]; then
  /usr/bin/install -m 0640 -o root -g "${worker_group}" "${script_dir}/worker.example.json" "${worker_config}"
fi
/usr/sbin/chown root:"${worker_group}" "${worker_config}"
/bin/chmod 0640 "${worker_config}"

if [[ -e "${worker_env}" || -e "${gateway_env}" ]]; then
  if [[ ! -e "${worker_env}" || ! -e "${gateway_env}" ]]; then
    echo "worker.env and gateway.env must either both exist or both be absent" >&2
    exit 1
  fi
else
  ipc_secret="$(/usr/bin/od -An -N48 -tx1 /dev/urandom | /usr/bin/tr -d ' \n')"
  /usr/bin/printf 'CFB_IPC_SECRET=%s\n' "${ipc_secret}" >"${worker_env}"
  /usr/bin/printf 'FEISHU_APP_ID=\nFEISHU_APP_SECRET=\nCFB_IPC_SECRET=%s\n' "${ipc_secret}" >"${gateway_env}"
fi
/usr/sbin/chown root:wheel "${worker_env}" "${gateway_env}"
/bin/chmod 0600 "${worker_env}" "${gateway_env}"
load_environment_files

worker_plist="${launchd_dir}/${worker_label}.plist"
gateway_plist="${launchd_dir}/${gateway_label}.plist"
render_plist "${script_dir}/${worker_label}.plist" "${worker_plist}"
render_plist "${script_dir}/${gateway_label}.plist" "${gateway_plist}"

if [[ -z "${feishu_app_id}" || -z "${feishu_app_secret}" ]]; then
  echo "Installed macOS Gateway/Worker files with separate OS accounts."
  echo "Edit ${gateway_env}, then rerun this installer to load both LaunchDaemons."
  exit 0
fi

/bin/launchctl bootout "system/${gateway_label}" >/dev/null 2>&1 || true
/bin/launchctl bootout "system/${worker_label}" >/dev/null 2>&1 || true
/bin/launchctl bootstrap system "${worker_plist}"
/bin/launchctl bootstrap system "${gateway_plist}"
/bin/launchctl enable "system/${worker_label}"
/bin/launchctl enable "system/${gateway_label}"

echo "Installed and started macOS Gateway/Worker with separate OS accounts."
echo "Worker status: launchctl print system/${worker_label}"
echo "Gateway status: launchctl print system/${gateway_label}"
