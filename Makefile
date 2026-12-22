VERSION ?= 0.0.0-dev
COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
PKG     := github.com/Redchar1992/go-tron/internal/version
LDFLAGS := -X $(PKG).Version=$(VERSION) -X $(PKG).GitCommit=$(COMMIT)

.PHONY: build run test vet fmt fmtcheck tidy clean oracle-ping oracle-corpus oracle-mainnet oracle-mainnet-live oracle-contract-block capture-mainnet-corpus capture-mainnet-live capture-contract-block capture-archive-prestate capture-holder-ledger capture-contract-history capture-resource-history capture-approval-history capture-bandwidth-history capture-asset-bandwidth capture-delegation-clocks contract-signoff

build:
	go build -ldflags "$(LDFLAGS)" -o bin/gotron ./cmd/gotron

run:
	go run -ldflags "$(LDFLAGS)" ./cmd/gotron

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

fmtcheck:
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "not gofmt-clean:"; echo "$$out"; exit 1; fi

tidy:
	go mod tidy

clean:
	rm -rf bin

oracle-ping:
	@printf '%s\n' '{"method":"ping"}' | tools/jtron-oracle/run.sh

oracle-corpus:
	@JTRON_ORACLE_INTEGRATION=1 go test -run 'TestJavaOracle(Corpus|RegressionVectors)' -count=1 ./internal/vmoracle

oracle-mainnet:
	@JTRON_ORACLE_INTEGRATION=1 go test -run 'TestJavaOracleMainnetContractCorpus' -count=1 ./internal/vmoracle

oracle-mainnet-live:
	@JTRON_ORACLE_INTEGRATION=1 go test -run 'TestJavaOracleMainnetLiveFixture' -count=1 ./internal/vmoracle

METERING_REPORT ?= $(CURDIR)/.cache/contract-signoff/mainnet-metering.json
HISTORY_REPORT ?= $(CURDIR)/.cache/contract-signoff/mainnet-history.json
FAULT_REPORT ?= $(CURDIR)/.cache/contract-signoff/mainnet-faults.json
CHECKPOINT_CONTROL_REPORT ?= $(CURDIR)/.cache/contract-signoff/control/checkpoint.json
SWEEP_REPORT ?= $(CURDIR)/.cache/contract-signoff/mainnet-sweeps.json
STORAGE_KEY_REPORT ?= $(CURDIR)/.cache/contract-signoff/mainnet-storage-keys.json
BANDWIDTH_REPORT ?= $(CURDIR)/.cache/contract-signoff/mainnet-bandwidth.json
ASSET_BANDWIDTH_REPORT ?= $(CURDIR)/.cache/contract-signoff/mainnet-asset-bandwidth.json
DELEGATION_REPORT ?= $(CURDIR)/.cache/contract-signoff/mainnet-delegation.json
CLOCK_REPORT ?= $(CURDIR)/.cache/contract-signoff/mainnet-clock.json
oracle-contract-block:
	@GOTRON_SWEEP_REPORT="$(SWEEP_REPORT)" GOTRON_DELEGATION_REPORT="$(DELEGATION_REPORT)" GOTRON_ASSET_BANDWIDTH_REPORT="$(ASSET_BANDWIDTH_REPORT)" GOTRON_STORAGE_KEY_REPORT="$(STORAGE_KEY_REPORT)" GOTRON_BANDWIDTH_REPORT="$(BANDWIDTH_REPORT)" GOTRON_CLOCK_REPORT="$(CLOCK_REPORT)" GOTRON_FAULT_REPORT="$(FAULT_REPORT)" GOTRON_HISTORY_REPORT="$(HISTORY_REPORT)" GOTRON_METERING_REPORT="$(METERING_REPORT)" JTRON_ORACLE_INTEGRATION=1 go test -run '^(TestJavaOracleMainnetContractBlock.*|TestJavaOracleDynamicEnergy)$$' -count=1 ./internal/vmoracle

capture-mainnet-corpus:
	@python3 test/differential/capture_contract_corpus.py

capture-mainnet-live:
	@python3 test/differential/capture_mainnet_live_calls.py

capture-contract-block:
	@python3 test/differential/capture_contract_block.py $(CAPTURE_ARGS)

# Opt-in only; the ordinary acceptance suite is completely offline.
capture-delegation-clocks:
	@python3 -B test/differential/capture_delegation_clocks.py --fetch $(CAPTURE_ARGS)

capture-asset-bandwidth:
	@python3 -B test/differential/capture_asset_bandwidth.py --fetch $(CAPTURE_ARGS)

capture-bandwidth-history:
	@python3 -B test/differential/capture_bandwidth_history.py --fetch $(CAPTURE_ARGS)

capture-approval-history:
	@python3 -B test/differential/capture_approval_history.py --fetch $(CAPTURE_ARGS)

capture-resource-history:
	@python3 -B test/differential/capture_resource_history.py --fetch $(CAPTURE_ARGS)

capture-contract-history:
	@python3 -B test/differential/capture_contract_history.py --fetch $(CAPTURE_ARGS)

capture-holder-ledger:
	@python3 -B test/differential/capture_holder_ledger.py --fetch $(CAPTURE_ARGS)

capture-archive-prestate:
	@python3 test/differential/capture_archive_prestate.py

.PHONY: snapshot-manifest capture-snapshot-manifest test-snapshot-manifest test-checkpoint-scan test-checkpoint-capture test-java-trace

# Only capture-snapshot-manifest contacts the official mirrors (metadata only).
# SNAPSHOT_DIR must be new for capture and point to a saved run for replay.
snapshot-manifest:
	@python3 -B test/differential/capture_snapshot_manifest.py

capture-snapshot-manifest:
	@python3 -B test/differential/capture_snapshot_manifest.py --fetch

test-snapshot-manifest:
	@python3 -B -m unittest discover -s test/differential -p 'test_snapshot_capture.py'

# Archived wire evidence and a temporary LevelDB handoff. No network or JVM.
test-checkpoint-scan:
	@GOPROXY=off go test -mod=readonly -p 1 -count=1 -timeout 60s -v \
		-run '^Test(CheckpointScan|MainnetContractBlockTarget)' ./internal/replay ./tools/checkpoint-capture

# Stand-in process and small private LevelDBs only. No FullNode or P2P.
test-checkpoint-capture:
	@GOPROXY=off GOTRON_BUNDLE_PYTHON=1 go test -mod=readonly -p 1 -count=1 -timeout 60s ./tools/checkpoint-capture
	@GOPROXY=off go test -mod=readonly -p 1 -count=1 -timeout 30s -run '^TestCheckpointBundle' ./internal/replay

# JDK-only wire and lifecycle controls. No Gradle or java-tron checkout.
test-java-trace:
	@GOTRON_TRACE_JDK=1 go test -mod=readonly -p 1 -count=1 -timeout 60s ./tools/jtron-oracle/trace

.PHONY: contract-checkpoint-target contract-checkpoint-preflight contract-signoff-strict test-checkpoint-gate test-checkpoint-diff

# Candidate only: never generate or adopt a new pin during strict replay.
contract-checkpoint-target:
	@GOPROXY=off go run -mod=readonly -p 1 ./cmd/gotron --contract-describe-target \
		--contract-replay="$${CHECKPOINT_FIXTURE-test/differential/testdata/contract_block.json}"

# PARENT, CHILD and (for strict replay) OUT are passed through the environment.
# Never substitute control artifacts when an operator input is absent.
contract-checkpoint-preflight:
	@python3 -B test/differential/check_checkpoint_inputs.py

contract-signoff-strict:
	@python3 -B test/differential/check_contract_signoff.py

test-checkpoint-gate:
	@python3 -B -m unittest discover -s test/differential -p 'test_checkpoint_*.py'

# Run the actual verifier and gotron on synthetic cold databases. Require
# matching read-set replay, rejection before execution and a one-key post-state failure.
test-checkpoint-diff: test-checkpoint-gate
	@GOPROXY=off GOTRON_BUNDLE_PYTHON=1 GOTRON_BUNDLE_GATE=1 go test -mod=readonly -p 1 -count=1 -timeout 180s -v \
		-run '^TestBundle(Rebuild|StrictExecution|StrictChildMismatch)$$' ./tools/checkpoint-capture
	@GOPROXY=off go test -mod=readonly -p 1 -count=1 -timeout 100s \
		-run '^Test(VM(TransactionStoragePreimages|RevertRollsBack)|MainnetContractBlock(AssetSponsorCheckpoint|CheckpointStrictPath))$$' \
		./internal/actuator ./internal/node

contract-signoff: test-checkpoint-gate
	@python3 -B -m unittest discover -s test/differential -p 'test_*capture.py'
	@GOTRON_CHECKPOINT_CONTROL_REPORT="$(CHECKPOINT_CONTROL_REPORT)" go test ./test/differential ./internal/actuator ./internal/tvm ./internal/checkpoint ./internal/consensus ./internal/node ./internal/replay ./internal/state ./internal/vmoracle -run '^TestMainnetContractBlock' -count=1 -v

# The exact consensus-version reference is separate from the compatibility JVM suite.
.PHONY: oracle-target-v37 capture-ordered-transfers capture-active-transfers capture-dual-transfers capture-single-transfers capture-sweeps capture-sweep-activity capture-fault-principal capture-recent-headers capture-hash-history capture-internal-actions capture-transaction-index
capture-transaction-index:
	@python3 -B test/differential/capture_transaction_index.py --fetch $(CAPTURE_ARGS)

capture-internal-actions:
	@python3 -B test/differential/capture_internal_actions.py --fetch $(CAPTURE_ARGS)

capture-sweep-activity:
	@python3 -B test/differential/capture_sweep_activity.py --fetch $(CAPTURE_ARGS)

capture-sweeps:
	@python3 -B test/differential/capture_sweeps.py --fetch $(CAPTURE_ARGS)

capture-single-transfers:
	@python3 -B test/differential/capture_ordered_transfers.py --singles --fetch $(CAPTURE_ARGS)

capture-dual-transfers:
	@python3 -B test/differential/capture_ordered_transfers.py --dual --fetch $(CAPTURE_ARGS)

capture-active-transfers:
	@python3 -B test/differential/capture_ordered_transfers.py --active --fetch $(CAPTURE_ARGS)

capture-ordered-transfers:
	@python3 -B test/differential/capture_ordered_transfers.py --fetch $(CAPTURE_ARGS)

capture-hash-history:
	@python3 -B test/differential/capture_hash_history.py --fetch $(CAPTURE_ARGS)

capture-recent-headers:
	@python3 -B test/differential/capture_recent_headers.py --fetch $(CAPTURE_ARGS)

oracle-target-v37:
	@test -n "$(JAVA_TRON_V37_ROOT)" || { echo "set JAVA_TRON_V37_ROOT to a clean GreatVoyage-v4.8.2.2 checkout" >&2; exit 2; }
	@JAVA_TRON_ROOT="$(abspath $(JAVA_TRON_V37_ROOT))" JTRON_ORACLE_CACHE="$(CURDIR)/.cache/jtron-oracle-v37" JTRON_TARGET_V37_INTEGRATION=1 GOTRON_STORAGE_KEY_REPORT="$(CURDIR)/.cache/contract-signoff/v37-storage-keys.json" GOTRON_HASH_HISTORY_REPORT="$(CURDIR)/.cache/contract-signoff/v37-hash-history.json" GOTRON_REWARD_REPORT="$(CURDIR)/.cache/contract-signoff/v37-rewards.json" GOTRON_COMMON_ADMISSION_REPORT="$(CURDIR)/.cache/contract-signoff/v37-common-admission.json" GOTRON_PERMISSIONS_REPORT="$(CURDIR)/.cache/contract-signoff/v37-permissions.json" GOTRON_TX_INDEX_REPORT="$(CURDIR)/.cache/contract-signoff/v37-transaction-index.json" GOTRON_SWEEP_REPORT="$(CURDIR)/.cache/contract-signoff/v37-sweeps.json" GOTRON_APPROVAL_FUNDING_REPORT="$(CURDIR)/.cache/contract-signoff/v37-bounded-approval.json" GOTRON_HEADER_REPORT="$(CURDIR)/.cache/contract-signoff/v37-headers.json" GOTRON_METERING_REPORT="$(CURDIR)/.cache/contract-signoff/v37-metering.json" GOTRON_FAULT_REPORT="$(CURDIR)/.cache/contract-signoff/v37-faults.json" go test -run '^TestJavaOracleTargetV37ContractCohort$$' -count=1 ./internal/vmoracle

capture-fault-principal:
	@python3 -B test/differential/capture_fault_principal.py --fetch $(CAPTURE_ARGS)
