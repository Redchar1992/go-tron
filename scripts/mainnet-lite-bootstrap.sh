#!/usr/bin/env bash
set -euo pipefail

# Stream-downloads an official TRON Mainnet LevelDB LiteFullNode snapshot,
# excludes tables go-tron never imports (such as pbft-sign-data and
# section-bloom), and imports directly into Pebble with --prune-source-tables
# so peak disk usage stays close to ~1.2x state size instead of 3x+.

MIRROR_URL="http://34.86.86.229"
ARCHIVE_URL=""
GOTRON_BIN=""
CONFIG_PATH=""
WORKDIR=""
TARGET_DIR=""
SKIP_EXTRACT_DIR=""
MIN_FREE_GB=140
RETAIN_BLOCKS=256
DRY_RUN=0
FORCE=0

usage() {
  cat <<'EOF'
Usage: mainnet-lite-bootstrap.sh --gotron <bin> --config <json> --workdir <dir> [options]

Options:
  --gotron <path>           Path to built gotron binary (required)
  --config <path>           Path to Mainnet config JSON (required)
  --workdir <dir>           Working directory for staging LevelDB & logs (required)
  --target <dir>            Destination Pebble directory (defaults to storage.dir in --config)
  --mirror <url>            Official LevelDB mirror base URL (default: http://34.86.86.229)
  --url <url>               Explicit LiteFullNode_output-directory.tgz URL (skips mirror auto-discovery)
  --skip-extract-dir <dir>  Reuse an already-extracted database/ directory and jump straight to import
  --min-free-gb <N>         Minimum free disk space in GiB required before starting (default: 140)
  --retain-blocks <N>       Blocks below snapshot tip to retain during import (default: 256)
  --dry-run                 Resolve mirror URL, print commands and disk checks, then exit
  --force                   Bypass the --min-free-gb safety check
  -h, --help                Show this help
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --gotron) GOTRON_BIN="$2"; shift 2 ;;
    --config) CONFIG_PATH="$2"; shift 2 ;;
    --workdir) WORKDIR="$2"; shift 2 ;;
    --target) TARGET_DIR="$2"; shift 2 ;;
    --mirror) MIRROR_URL="${2%/}"; shift 2 ;;
    --url) ARCHIVE_URL="$2"; shift 2 ;;
    --skip-extract-dir) SKIP_EXTRACT_DIR="$2"; shift 2 ;;
    --min-free-gb) MIN_FREE_GB="$2"; shift 2 ;;
    --retain-blocks) RETAIN_BLOCKS="$2"; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    --force) FORCE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [[ -z "$GOTRON_BIN" || -z "$CONFIG_PATH" || -z "$WORKDIR" ]]; then
  echo "ERROR: --gotron, --config, and --workdir are required." >&2
  usage >&2
  exit 2
fi

if [[ ! -x "$GOTRON_BIN" ]]; then
  echo "ERROR: gotron binary is not executable: $GOTRON_BIN" >&2
  exit 1
fi
if [[ ! -f "$CONFIG_PATH" ]]; then
  echo "ERROR: config file not found: $CONFIG_PATH" >&2
  exit 1
fi

echo "==> Verifying Mainnet config profile..."
"$GOTRON_BIN" --check-network -c "$CONFIG_PATH"

mkdir -p "$WORKDIR"

# Resolve latest LevelDB LiteFullNode archive URL from mirror directory index.
if [[ -z "$SKIP_EXTRACT_DIR" && -z "$ARCHIVE_URL" ]]; then
  echo "==> Discovering latest backup directory at $MIRROR_URL/ ..."
  LATEST_DIR="$(curl -fsSL --max-time 20 "$MIRROR_URL/" \
    | grep -oE 'backup[0-9]{8}/' \
    | sort -u \
    | tail -n 1 || true)"
  if [[ -z "$LATEST_DIR" ]]; then
    echo "ERROR: failed to locate backupYYYYMMDD/ directory at $MIRROR_URL/" >&2
    exit 1
  fi
  ARCHIVE_URL="$MIRROR_URL/${LATEST_DIR}LiteFullNode_output-directory.tgz"
fi

if [[ -z "$SKIP_EXTRACT_DIR" ]]; then
  echo "==> Archive URL: $ARCHIVE_URL"
  CONTENT_LEN="$(curl -fsSI --max-time 20 "$ARCHIVE_URL" | awk 'tolower($0) ~ /^content-length:/ {gsub("\r",""); print $2}' | tail -n 1 || true)"
  if [[ -n "$CONTENT_LEN" ]]; then
    SIZE_GIB="$(awk -v b="$CONTENT_LEN" 'BEGIN {printf "%.1f", b / (1024*1024*1024)}')"
    echo "==> Remote archive size: ${SIZE_GIB} GiB (${CONTENT_LEN} bytes)"
  fi
fi

# Check free disk space on WORKDIR mount.
AVAIL_KB="$(df -Pk "$WORKDIR" | awk 'NR==2 {print $4}')"
AVAIL_GIB=$(( AVAIL_KB / 1024 / 1024 ))
echo "==> Free space on $WORKDIR: ${AVAIL_GIB} GiB (required >= ${MIN_FREE_GB} GiB)"
if (( AVAIL_GIB < MIN_FREE_GB )) && (( FORCE == 0 )); then
  echo "ERROR: insufficient free disk space (${AVAIL_GIB} GiB < ${MIN_FREE_GB} GiB). Free space or pass --force." >&2
  exit 1
fi

# Must stay in sync with checkpoint.ExcludableLevelDBTables() in internal/checkpoint/import.go.
# Never exclude tmp, checkpoint, or info.properties so consolidation checks stay genuine.
EXCLUDABLE_TABLES=(
  pbft-sign-data
  section-bloom
  tree-block-index
  trans-cache
  transactionRetStore
  transactionHistoryStore
  account-index
  accountid-index
  account-trace
  account-asset-issue
  accountTrie
  balance-trace
  block_KDB
  common
  common-database
  exchange
  IncrementalMerkleTree
  IncrementalMerkleVoucher
  nullifier
  zkProof
  peers
)

TAR_EXCLUDES=()
for tbl in "${EXCLUDABLE_TABLES[@]}"; do
  TAR_EXCLUDES+=( "--exclude=*/${tbl}" "--exclude=*/${tbl}/*" )
done

STAGING_DIR="$WORKDIR/lite-leveldb-staging"
IMPORT_ARGS=(
  -c "$CONFIG_PATH"
  --prune-source-tables
  --import-retain-blocks "$RETAIN_BLOCKS"
)
if [[ -n "$TARGET_DIR" ]]; then
  IMPORT_ARGS+=( --import-out "$TARGET_DIR" )
fi

if (( DRY_RUN == 1 )); then
  echo "==> [DRY RUN] Would stream extract into: $STAGING_DIR"
  echo "==> [DRY RUN] Tar exclude count: ${#EXCLUDABLE_TABLES[@]} tables (${EXCLUDABLE_TABLES[*]})"
  echo "==> [DRY RUN] Would run: $GOTRON_BIN ${IMPORT_ARGS[*]} --import-snapshot <extracted-database-dir>"
  exit 0
fi

if [[ -n "$SKIP_EXTRACT_DIR" ]]; then
  DB_DIR="$SKIP_EXTRACT_DIR"
  echo "==> Skipping download/extract; using existing database dir: $DB_DIR"
else
  if [[ -e "$STAGING_DIR" ]]; then
    echo "ERROR: staging dir already exists: $STAGING_DIR (remove it or pass --skip-extract-dir)" >&2
    exit 1
  fi
  mkdir -p "$STAGING_DIR"
  echo "==> Streaming download + filtered extract (single-threaded per TRON mirror policy)..."
  echo "    Start time: $(date -u '+%Y-%m-%dT%H:%M:%SZ')"
  curl -fsSL --retry 3 --retry-delay 5 --retry-connrefused --speed-limit 10240 --speed-time 180 "$ARCHIVE_URL" \
    | tar -xz -C "$STAGING_DIR" "${TAR_EXCLUDES[@]}"
  echo "==> Streamed extract complete at $(date -u '+%Y-%m-%dT%H:%M:%SZ')"

  PROPS_DIR="$(find "$STAGING_DIR" -maxdepth 4 -type d -name properties | head -n 1 || true)"
  if [[ -z "$PROPS_DIR" ]]; then
    echo "ERROR: could not find properties/ store inside $STAGING_DIR" >&2
    exit 1
  fi
  DB_DIR="$(dirname "$PROPS_DIR")"
fi

echo "==> Extracted LevelDB table breakdown ($DB_DIR):"
du -sh "$DB_DIR"/* 2>/dev/null | sort -h || true
du -sh "$DB_DIR" || true

echo "==> Running go-tron --import-snapshot --prune-source-tables ..."
"$GOTRON_BIN" "${IMPORT_ARGS[@]}" --import-snapshot "$DB_DIR" | tee "$WORKDIR/import-report.json"

if [[ -z "$SKIP_EXTRACT_DIR" && -d "$STAGING_DIR" ]]; then
  echo "==> Cleaning up emptied staging directory: $STAGING_DIR"
  rm -rf "$STAGING_DIR"
fi

echo "==> Bootstrap complete! Disk summary:"
df -h "$WORKDIR"
echo "==> Start live Mainnet sync with:"
echo "    $GOTRON_BIN -c $CONFIG_PATH --live-sync"
