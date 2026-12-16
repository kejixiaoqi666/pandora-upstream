#!/usr/bin/env bash
set -euo pipefail
umask 077
[[ $EUID != 0 && $(postgres -V) == *' 18.'* ]]
[[ -z ${!PGBACKREST_@} && ${TMPDIR:-/tmp} =~ ^/[a-zA-Z0-9_./-]+$ ]]
tool=$(dirname "$(realpath "$0")")/pitr.sh
dir=$(mktemp -d "${TMPDIR:-/tmp}/wal.XXXXXXXX")
cleanup() {
  if [[ -f $dir/src/postmaster.pid ]]; then pg_ctl -D "$dir/src" -m immediate -w stop; fi
  rm -rf -- "$dir"
}
trap cleanup EXIT
unset PGHOSTADDR PGSERVICE PGOPTIONS
export PGHOST=$dir PGPORT=5432 PGUSER=postgres PGDATABASE=postgres
conf=$dir/br.conf
mkdir "$dir/log"
cat >"$conf" <<EOF
[global]
repo1-path=$dir/repo
repo1-retention-full=2
repo1-cipher-type=aes-256-cbc
repo1-cipher-pass=$(openssl rand -hex 32)
lock-path=$dir/lock
log-path=$dir/log
start-fast=y
[pandora]
pg1-path=$dir/src
pg1-socket-path=$dir
pg1-user=postgres
EOF
initdb -D "$dir/src" -U postgres -A trust --no-locale >/dev/null
cat >>"$dir/src/postgresql.conf" <<EOF
listen_addresses = ''
unix_socket_directories = '$dir'
archive_mode = on
archive_command = '$(command -v pgbackrest) --config=$conf --stanza=pandora archive-push "%p"'
EOF
pg_ctl -D "$dir/src" -l "$dir/source.log" -w start
br=(pgbackrest --config="$conf" --stanza=pandora)
"${br[@]}" stanza-create
"$tool" full "$conf"
sql=(psql -XqAtw -v ON_ERROR_STOP=1)
"${sql[@]}" -c 'CREATE DATABASE synthetic'
"${sql[@]}" -d synthetic -c 'CREATE TABLE sample AS SELECT generate_series(1,1024) AS n'
middle=$("${sql[@]}" -c 'SELECT pg_walfile_name(pg_switch_wal())')
point=$("$tool" mark "$conf")
"${sql[@]}" -c 'DROP DATABASE synthetic'
"${br[@]}" check
pg_ctl -D "$dir/src" -m fast -w stop
mv "$dir/src" "$dir/offline"
export PGDATABASE=synthetic
verify() { "$tool" verify "$conf" <<<"$1"; }
verify "$point" | grep 'offsite=unproven fast_path=denied'
read -r label sys timeline lsn name <<<"$point"
if verify "$label $sys $timeline 0/1 $name"; then exit 1; fi
segment=$(find "$dir/repo/archive" -type f -name "$middle-*" -print)
mv "$segment" "$dir/missing"
if verify "$point"; then echo '缺段误放行' >&2; exit 1; fi
echo "已拒绝缺段 $middle，目标 $lsn"
mv "$dir/missing" "$segment"
verify "$point"
