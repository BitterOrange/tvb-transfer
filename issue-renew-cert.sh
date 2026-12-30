#!/usr/bin/env bash
set -euo pipefail
umask 077

usage() {
  cat <<'HELP'
Usage: bash issue-renew-cert.sh [options]
  --mode MODE               setup|issue|renew|schedule|unschedule (default: renew)
                           schedule installs a twice-daily renewal (systemd timer when run
                           as root on systemd, otherwise prints a crontab line)
  --domain HOST             Default: tls.server_name from --config
  --config PATH             Relay config used for the domain (default: <base-dir>/config.json)
  --email ADDRESS           Optional ACME contact email, entered locally
  --lego PATH               lego v5 executable (default: lego)
  --relay PATH              Relay executable used to validate the certificate/key
  --base-dir PATH           Install directory (default: this script's directory)
  --credential-dir PATH     Default: <base-dir>/.secrets
  --state-dir PATH          Default: <base-dir>/.acme
  --certificate-dir PATH    Default: <base-dir>/.certs
  --dns-resolvers HOST:PORT Recursive DNS servers, comma-separated; overrides LEGO_DNS_RESOLVERS
                           Default when neither is set: 223.5.5.5:53
  --renew-days NUMBER       Optional renewal threshold; default uses lego ARI/dynamic policy
  --accept-tos              Explicitly accept the current Let's Encrypt terms
  --staging                 Use test CA, separate .acme-staging/ and .certs-staging/
  --replace-credentials     Allow setup to replace existing local credentials
  --service-user USER       schedule: user the systemd renewal runs as
                           (default: owner of the credential directory or base directory)
  --unit-name NAME          schedule/unschedule: systemd unit name (default: tvb-transfer-renew)
  --systemd-dir PATH        schedule/unschedule: unit directory (default: /etc/systemd/system)
  --print-only              schedule: print the units and crontab line without installing
  --help
HELP
}
fail() { printf '%s\n' "$*" >&2; exit 1; }
warn() { printf 'Warning: %s\n' "$*" >&2; }
is_root() { [[ $(id -u) == 0 ]]; }
has_systemd() { [[ -d /run/systemd/system ]] && command -v systemctl >/dev/null; }
absolute_path() {
  local value=$1
  [[ $value == /* ]] || value=$PWD/$value
  if command -v realpath >/dev/null; then realpath -m -- "$value"; else printf '%s\n' "$value"; fi
}
# Reads one string field from the relay config. jq is used when present; the
# fallback only needs the key to be unique, which holds for server_name/cert_file.
config_string() {
  local file=$1 key=$2 body pattern
  if command -v jq >/dev/null; then
    jq -er --arg key "$key" '.tls[$key] // empty | strings' -- "$file" 2>/dev/null || true
    return
  fi
  body=$(head -c 65536 -- "$file")
  pattern="\"$key\"[[:space:]]*:[[:space:]]*\"([^\"\\\\]*)\""
  if [[ $body =~ $pattern ]]; then printf '%s\n' "${BASH_REMATCH[1]}"; fi
}
# A bare executable name next to the script wins, so timers and cron do not depend on PATH.
resolve_executable() {
  local value=$1 found
  if [[ $value != */* && -x $base_dir/$value ]]; then
    value=$base_dir/$value
  fi
  found=$(command -v -- "$value") || return 1
  [[ $found == /* ]] || found=$(absolute_path "$found")
  printf '%s\n' "$found"
}
mode=renew
domain=''
config_path=''
email=''
lego=lego
relay=''
base_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
credential_dir=''
state_dir=''
certificate_dir=''
# Use an explicit resolver instead of lego's platform-dependent fallback.
# Command-line selection wins over the environment; propagation checks stay enabled.
dns_resolvers=${LEGO_DNS_RESOLVERS:-223.5.5.5:53}
renew_days=0
accept_tos=false
staging=false
replace_credentials=false
service_user=''
service_user_explicit=false
unit_name=tvb-transfer-renew
systemd_dir=/etc/systemd/system
print_only=false
script_path=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)/$(basename -- "${BASH_SOURCE[0]}")
script_dir=${script_path%/*}
dns_resolvers_explicit=false
[[ -z ${LEGO_DNS_RESOLVERS:-} ]] || dns_resolvers_explicit=true
explicit_dirs=()
while (($#)); do
  case "$1" in
    --mode|--domain|--config|--email|--lego|--relay|--base-dir|--credential-dir|--state-dir|--certificate-dir|--renew-days|--dns-resolvers|--service-user|--unit-name|--systemd-dir)
      (($# >= 2)) || fail "Missing value for $1"
      case "$1" in
        --mode) mode=$2 ;; --domain) domain=$2 ;; --config) config_path=$2 ;; --email) email=$2 ;;
        --lego) lego=$2 ;; --relay) relay=$2 ;; --base-dir) base_dir=$2 ;;
        --credential-dir) credential_dir=$2; explicit_dirs+=(--credential-dir) ;;
        --state-dir) state_dir=$2; explicit_dirs+=(--state-dir) ;;
        --certificate-dir) certificate_dir=$2; explicit_dirs+=(--certificate-dir) ;;
        --renew-days) renew_days=$2 ;; --dns-resolvers) dns_resolvers=$2; dns_resolvers_explicit=true ;;
        --service-user) service_user=$2; service_user_explicit=true ;; --unit-name) unit_name=$2 ;; --systemd-dir) systemd_dir=$2 ;;
      esac
      shift 2 ;;
    --accept-tos) accept_tos=true; shift ;;
    --staging) staging=true; shift ;;
    --replace-credentials) replace_credentials=true; shift ;;
    --print-only) print_only=true; shift ;;
    --help|-h) usage; exit 0 ;;
    *) fail "Unknown option: $1" ;;
  esac
done
case "$mode" in setup|issue|renew|schedule|unschedule) ;; *) fail 'Mode must be setup, issue, renew, schedule, or unschedule.' ;; esac
[[ $unit_name =~ ^[A-Za-z0-9._-]{1,64}$ ]] || fail 'unit-name may contain only letters, digits, dot, underscore, and hyphen.'
[[ $renew_days =~ ^[0-9]+$ && ${#renew_days} -le 3 ]] || fail 'renew-days must be an integer from 0 to 365.'
renew_days=$((10#$renew_days))
((renew_days <= 365)) || fail 'renew-days must be 0 to 365.'
base_dir=$(cd -- "$base_dir" && pwd -P)
server=https://acme-v02.api.letsencrypt.org/directory
state_default=.acme
cert_default=.certs
if $staging; then
  [[ -z $certificate_dir && -z $state_dir ]] || fail 'Staging uses .acme-staging and .certs-staging; omit --state-dir and --certificate-dir.'
  server=https://acme-staging-v02.api.letsencrypt.org/directory
  state_default=.acme-staging
  cert_default=.certs-staging
fi
credential_dir=${credential_dir:-.secrets}
state_dir=${state_dir:-$state_default}
certificate_dir=${certificate_dir:-$cert_default}
[[ $credential_dir == /* ]] || credential_dir=$base_dir/$credential_dir
[[ $state_dir == /* ]] || state_dir=$base_dir/$state_dir
[[ $certificate_dir == /* ]] || certificate_dir=$base_dir/$certificate_dir
access_file=$credential_dir/alicloud-access-key
secret_file=$credential_dir/alicloud-secret-key
if [[ $mode == setup ]]; then
  mkdir -p -- "$credential_dir"
  chmod 700 -- "$credential_dir"
  if [[ -e $access_file || -e $secret_file ]] && ! $replace_credentials; then
    fail 'Credential files exist. Use --replace-credentials only when intentionally rotating them.'
  fi
  [[ -t 0 ]] || fail 'Credential setup requires an interactive terminal.'
  IFS= read -r -s -p 'Dedicated RAM AccessKey ID (hidden): ' access
  printf '\n'
  IFS= read -r -s -p 'Dedicated RAM AccessKey secret (hidden): ' secret
  printf '\n'
  [[ -n $access && -n $secret ]] || fail 'Both credentials are required.'
  printf '%s' "$access" > "$access_file"
  printf '%s' "$secret" > "$secret_file"
  chmod 600 -- "$access_file" "$secret_file"
  unset access secret
  printf 'Credentials saved in %s (directory 0700, files 0600).\n' "$credential_dir"
  exit 0
fi
if [[ $mode == unschedule ]]; then
  if is_root && has_systemd; then
    if [[ -e $systemd_dir/$unit_name.timer || -e $systemd_dir/$unit_name.service ]]; then
      systemctl disable --now "$unit_name.timer" 2>/dev/null || true
      rm -f -- "$systemd_dir/$unit_name.timer" "$systemd_dir/$unit_name.service"
      systemctl daemon-reload
      printf 'Removed %s.timer and %s.service.\n' "$unit_name" "$unit_name"
    else
      printf '%s.timer is not installed; nothing to remove.\n' "$unit_name"
    fi
  else
    printf 'No systemd timer is managed for this user. If you used cron, run "crontab -e" and delete the line containing %s.\n' "$script_path"
  fi
  exit 0
fi
[[ -n $dns_resolvers && $dns_resolvers != *[[:space:]]* ]] || fail 'dns-resolvers must contain comma-separated host:port values without whitespace.'
# Relative --config values are resolved from the base directory, like the other paths.
config_path=${config_path:-config.json}
[[ $config_path == /* ]] || config_path=$base_dir/$config_path
config_path=$(absolute_path "$config_path")
domain_from_config=false
if [[ -z $domain ]]; then
  domain_from_config=true
  [[ -f $config_path ]] || fail "Config file not found: $config_path. Copy config.example.json to config.json and set tls.server_name, or pass --domain."
  domain=$(config_string "$config_path" server_name)
  [[ -n $domain ]] || fail "tls.server_name is missing in $config_path. Set it to the public hostname, or pass --domain."
  [[ ${domain,,} != tvb.example.com ]] || fail "tls.server_name in $config_path is still the placeholder tvb.example.com. Set the real public hostname first."
  configured_cert=$(config_string "$config_path" cert_file)
  if ! $staging && [[ -n $configured_cert ]]; then
    [[ $configured_cert == /* ]] || configured_cert=$(dirname -- "$config_path")/$configured_cert
    configured_cert=$(absolute_path "$configured_cert")
    deployed_cert=$(absolute_path "$certificate_dir/fullchain.pem")
    [[ $configured_cert == "$deployed_cert" ]] || warn "config tls.cert_file ($configured_cert) differs from the deployment target ($deployed_cert). Pass --certificate-dir or update the config."
  fi
fi
domain=${domain,,}
[[ ${#domain} -le 253 && $domain =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$ ]] || fail 'Provide one public DNS hostname, without scheme, port, wildcard, or path.'
if [[ $mode == issue ]] && ! $accept_tos; then
  fail 'Read https://letsencrypt.org/repository/ and run again with --accept-tos if you agree.'
fi
lego=$(resolve_executable "$lego") || fail 'lego was not found. Download an official lego v5 release or use --lego PATH.'
version=$("$lego" --version)
[[ $version =~ version[[:space:]]+v?5\. ]] || fail 'This script requires lego v5; v4 uses a different CLI/storage format.'
relay=$(resolve_executable "${relay:-$base_dir/tvb-transfer}") || fail 'The relay executable was not found. Use --relay PATH.'
if [[ $mode == schedule ]]; then
  [[ -s $state_dir/certificates/$domain.crt ]] || warn 'No certificate exists in the selected ACME state directory yet. Scheduled renewals fail until --mode issue --accept-tos succeeds.'
  bash_path=$(command -v bash)
  # Only paths and public options go into the unit/crontab; credentials stay in the 0700 directory.
  args=(--mode renew --base-dir "$base_dir" --lego "$lego" --relay "$relay")
  if $domain_from_config; then args+=(--config "$config_path"); else args+=(--domain "$domain"); fi
  ! $dns_resolvers_explicit || args+=(--dns-resolvers "$dns_resolvers")
  # ${a[@]+...} keeps an empty array safe under set -u on bash < 4.4.
  for option in ${explicit_dirs[@]+"${explicit_dirs[@]}"}; do
    case "$option" in
      --credential-dir) args+=("$option" "$credential_dir") ;;
      --state-dir) args+=("$option" "$state_dir") ;;
      --certificate-dir) args+=("$option" "$certificate_dir") ;;
    esac
  done
  ((renew_days == 0)) || args+=(--renew-days "$renew_days")
  ! $staging || args+=(--staging)
  # systemd and cron both split on spaces and treat % (and $ for systemd) specially; keep values plain.
  safe_value='^[][A-Za-z0-9._/@+:,=-]+$'
  for value in "$bash_path" "$script_path" "${args[@]}"; do
    [[ $value =~ $safe_value ]] || fail "Value not supported in a unit/crontab line (use a path without spaces or special characters): $value"
  done
  exec_line="$bash_path $script_path ${args[*]}"
  cron_line="$((RANDOM % 60)) 3,15 * * * $exec_line"
  install_systemd=false
  if ! $print_only && is_root && has_systemd; then install_systemd=true; fi
  if $install_systemd || $print_only; then
    if [[ -z $service_user ]]; then
      if [[ -d $credential_dir ]]; then service_user=$(stat -c %U -- "$credential_dir"); else service_user=$(stat -c %U -- "$base_dir"); fi
    fi
    [[ $service_user =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ ]] || fail "Invalid service user: $service_user"
    id -u -- "$service_user" >/dev/null 2>&1 || fail "Service user does not exist: $service_user"
    if [[ $service_user == root ]] && $install_systemd && ! $service_user_explicit; then
      fail 'Refusing to run renewals as root by default. Pass --service-user root to insist, or pass --service-user USER (the user that runs tvb-transfer and owns .secrets/ and .acme/).'
    fi
    for unit in service timer; do
      [[ -f $script_dir/deploy/systemd/tvb-transfer-renew.$unit ]] || fail "Missing template: $script_dir/deploy/systemd/tvb-transfer-renew.$unit"
    done
    render_unit() {
      # Template-only header lines are replaced by a "generated" note.
      printf '# Generated by issue-renew-cert.sh --mode schedule; re-run it to update, do not edit.\n'
      sed -e '/^# Template rendered by:/d' -e '/^# @PLACEHOLDERS@/d' \
          -e "s|@SERVICE_USER@|$service_user|g" -e "s|@WORKING_DIRECTORY@|$base_dir|g" \
          -e "s|@EXEC_START@|$exec_line|g" -e "s|@UNIT_NAME@|$unit_name|g" -- "$script_dir/deploy/systemd/tvb-transfer-renew.$1"
    }
  fi
  if $print_only; then
    printf '# %s/%s.service\n' "$systemd_dir" "$unit_name"
    render_unit service
    printf '\n# %s/%s.timer\n' "$systemd_dir" "$unit_name"
    render_unit timer
    printf '\n# crontab line for %s (cron fallback)\n%s\n' "$service_user" "$cron_line"
    exit 0
  fi
  if $install_systemd; then
    for unit in service timer; do
      temp=$(mktemp "$systemd_dir/.$unit_name.$unit.XXXXXXXX")
      render_unit "$unit" > "$temp"
      chmod 644 -- "$temp"
      mv -f -- "$temp" "$systemd_dir/$unit_name.$unit"
    done
    systemctl daemon-reload
    systemctl enable --now "$unit_name.timer"
    printf 'Installed %s.timer (twice daily, randomized delay) running as %s.\n' "$unit_name" "$service_user"
    printf 'Test now:  systemctl start %s.service && journalctl -u %s.service -n 50\n' "$unit_name" "$unit_name"
    printf 'Next run:  systemctl list-timers %s.timer\n' "$unit_name"
    exit 0
  fi
  if is_root; then
    warn 'systemd was not detected. Add the line below to the crontab of the user that runs tvb-transfer (crontab -u USER -e), not to root.'
  else
    printf 'Not running as root, so no systemd timer was installed (re-run with sudo to install one).\n'
  fi
  printf 'Add this line with "crontab -e" as the user that owns .secrets/ and .acme/:\n\n%s\n\n' "$cron_line"
  printf 'Run the command part once by hand first; it must exit 0.\n'
  exit 0
fi
command -v flock >/dev/null || fail 'flock (util-linux) is required to prevent concurrent renewals.'
mkdir -p -- "$state_dir" "$certificate_dir"
chmod 700 -- "$state_dir" "$certificate_dir"
exec 9> "$state_dir/renew.lock"
flock -n 9 || fail 'Another certificate job is running.'
source_cert=$state_dir/certificates/$domain.crt
source_key=$state_dir/certificates/$domain.key
if [[ $mode == renew && (! -s $source_cert || ! -s $source_key) ]]; then
  fail 'No existing certificate in the selected ACME state directory. Run --mode issue --accept-tos first.'
fi
if [[ -e $access_file || -e $secret_file ]]; then
  [[ -s $access_file && -s $secret_file ]] || fail 'Both credential files are required. Run --mode setup.'
  chmod 700 -- "$credential_dir"
  chmod 600 -- "$access_file" "$secret_file"
  unset ALICLOUD_ACCESS_KEY ALICLOUD_SECRET_KEY
  export ALICLOUD_ACCESS_KEY_FILE=$access_file ALICLOUD_SECRET_KEY_FILE=$secret_file
fi
[[ -n ${ALICLOUD_ACCESS_KEY:-${ALICLOUD_ACCESS_KEY_FILE:-}} && -n ${ALICLOUD_SECRET_KEY:-${ALICLOUD_SECRET_KEY_FILE:-}} ]] || fail 'Missing AliDNS credentials. Run --mode setup or set ALICLOUD_* environment variables locally.'
export ALICLOUD_PROPAGATION_TIMEOUT=${ALICLOUD_PROPAGATION_TIMEOUT:-300}
args=(run --path "$state_dir" --server "$server" --account-id tvb-transfer --cert.name "$domain"
      --domains "$domain" --dns alidns --dns.resolvers "$dns_resolvers"
      --no-bundle=false --renew-force=false "--accept-tos=$accept_tos")
[[ -z $email ]] || args+=(--email "$email")
((renew_days == 0)) || args+=(--renew-days "$renew_days")
printf 'lego v5: checking certificate for %s (%s).\n' "$domain" "$mode"
printf 'DNS resolvers: %s\n' "$dns_resolvers"
"$lego" "${args[@]}" || fail 'lego failed; the deployed certificate was not changed.'
[[ -s $source_cert && -s $source_key ]] || fail 'lego did not produce both certificate and private key.'
target_cert=$certificate_dir/fullchain.pem
target_key=$certificate_dir/privkey.pem
if cmp -s -- "$source_cert" "$target_cert" && cmp -s -- "$source_key" "$target_key"; then
  printf 'Certificate is unchanged; nothing to deploy.\n'
  exit 0
fi
cert_temp=''
key_temp=''
cleanup() {
  [[ -z $cert_temp ]] || rm -f -- "$cert_temp"
  [[ -z $key_temp ]] || rm -f -- "$key_temp"
}
trap cleanup EXIT
cert_temp=$(mktemp "$certificate_dir/.fullchain.XXXXXXXX")
key_temp=$(mktemp "$certificate_dir/.privkey.XXXXXXXX")
cat -- "$source_cert" > "$cert_temp"
cat -- "$source_key" > "$key_temp"
chmod 600 -- "$cert_temp" "$key_temp"
"$relay" tls-check -cert "$cert_temp" -key "$key_temp" -server-name "$domain" || fail 'Certificate/key validation failed; the deployed certificate was not changed.'
# Individual renames are atomic; the relay keeps its old pair until both new files validate.
mv -f -- "$key_temp" "$target_key"
mv -f -- "$cert_temp" "$target_cert"
printf 'Certificate deployed to %s. The running relay reloads it automatically.\n' "$certificate_dir"
if $staging; then
  printf 'Staging certificates are untrusted test certificates. Production certs were not changed.\n'
fi
