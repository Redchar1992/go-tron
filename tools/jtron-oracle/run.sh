#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
go_tron_root="$(cd "$script_dir/../.." && pwd)"
java_tron_root="${JAVA_TRON_ROOT:-$(cd "$go_tron_root/../java-tron" && pwd)}"
java_home="${JAVA_HOME:-$(/usr/libexec/java_home -v 17)}"
cache_dir="${JTRON_ORACLE_CACHE:-$go_tron_root/.cache/jtron-oracle}"
mkdir -p "$cache_dir"
cache_dir="$(cd "$cache_dir" && pwd)"
classpath_file="$cache_dir/classpath"
java_revision="$(git -C "$java_tron_root" rev-parse HEAD)"
java_release="$(git -C "$java_tron_root" describe --tags --exact-match --match 'GreatVoyage-v*' "$java_revision" 2>/dev/null || printf %s untagged)"
# v37 splits the constant-call table from the real transaction table.
oracle_api=v35
if [[ "$java_revision" == d5c3d1d1fd0cad12f09c4346d6ac937ab2cbb071 ]]; then
  oracle_api=v37
fi
if [[ -n "$(git -C "$java_tron_root" status --porcelain --untracked-files=normal)" ]]; then
  java_revision="$java_revision-dirty"
  java_release="$java_release-dirty"
fi

JAVA_HOME="$java_home" "$java_tron_root/gradlew" \
  --no-daemon \
  -p "$java_tron_root" \
  -I "$script_dir/gradle/init.gradle" \
  -PjtronOracleApi="$oracle_api" \
  -PjtronOracleRoot="$script_dir" \
  -PoracleClasspathFile="$classpath_file" \
  :framework:writeJtronOracleClasspath </dev/null >&2

cd "$cache_dir" # keep java-tron logs out of the calling Go package
exec "$java_home/bin/java" \
  -DjavaTronRoot="$java_tron_root" -DjavaTronRevision="$java_revision" -DjavaTronVersion="$java_release" \
  -cp "$(cat "$classpath_file")" \
  org.tron.tools.vmoracle.JtronOracleMain
