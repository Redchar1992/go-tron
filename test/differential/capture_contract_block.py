#!/usr/bin/env python3
"""Capture one complete mainnet block and a selected contract receipt.

The resulting JSON is the input to ``go test ./test/differential -run
TestMainnetContractBlockSignoff``.  ``getblockbynum`` supplies every transaction (including
the modern ``ret`` entries that are part of the transaction Merkle leaf); the selected
``gettransactioninfobyid`` response supplies the execution receipt and event logs.

An execution sign-off also needs the callee's historical code/storage/balances.  Public
TronGrid endpoints expose current state, not an archive snapshot, so pass a separately
captured ``PreState`` JSON with ``--prestate`` when available.  Without it this script still
produces an auditable block/root fixture, but the contract execution scope is intentionally
not expected to pass until the archive snapshot is supplied.

Examples::

    python3 test/differential/capture_contract_block.py --block 86495208 \
      --tx-id 8e3efb2ba844658ce649b57b5775463c579043da3b935e40b68833298d7e23f3 \
      --prestate /path/to/prestate.json --storage-writes /path/to/storage.json \
      --chainstate /path/to/chainstate.json --compare-energy

The default endpoint is TronGrid mainnet; override it with ``TRONGRID_BASE`` for a compatible
gateway.  Network capture is deliberately separate from the offline Go test.
"""

import argparse
import gzip
import hashlib
import json
import os
import subprocess
from datetime import datetime, timezone
from pathlib import Path


BASE = os.environ.get("TRONGRID_BASE", "https://api.trongrid.io/wallet").rstrip("/")
DEFAULT_OUTPUT = os.path.join(os.path.dirname(__file__), "..", "..", ".cache", "contract_block.capture.json")


def call_bytes(endpoint, payload):
    return subprocess.check_output([
        "curl", "-fsS", "--max-time", "60", "--max-filesize", str(32 << 20), "-X", "POST", f"{BASE}/{endpoint}",
        "-H", "Content-Type: application/json", "-d", json.dumps(payload),
    ])


def call(endpoint, payload):
    response = json.loads(call_bytes(endpoint, payload))
    if response.get("Error") or response.get("error"):
        raise RuntimeError(f"{endpoint} failed: {response}")
    return response


def tx_fixture(tx):
    return {
        "txID": tx["txID"],
        "rawDataHex": tx["raw_data_hex"],
        "signatures": tx.get("signature", []),
        # Result is part of Transaction.toByteArray(), hence part of txTrieRoot.
        "ret": [
            {"ret": item.get("ret", ""), "contractRet": item.get("contractRet", "")}
            for item in tx.get("ret", [])
        ],
    }


def header_fixture(block):
    header = block["block_header"]["raw_data"]
    return {
        "number": header.get("number", 0),
        "blockID": block["blockID"],
        "timestamp": header.get("timestamp", 0),
        "parentHash": header.get("parentHash", ""),
        "txTrieRoot": header.get("txTrieRoot", ""),
        "witnessAddress": header.get("witness_address", ""),
        "witnessId": header.get("witness_id", 0),
        "version": header.get("version", 0),
        "accountStateRoot": header.get("accountStateRoot", ""),
    }


def block_fixture(block):
    return {**header_fixture(block), "transactions": [tx_fixture(tx) for tx in block["transactions"]]}


def is_contract(tx):
    return any(item.get("type") in ("CreateSmartContract", "TriggerSmartContract")
               for item in tx.get("raw_data", {}).get("contract", []))


def select_transaction(block, tx_id):
    transactions = block.get("transactions", [])
    if tx_id:
        for tx in transactions:
            if tx.get("txID", "").lower() == tx_id.lower():
                if not is_contract(tx):
                    raise ValueError(f"{tx_id} is not a TVM transaction")
                return tx
        raise RuntimeError(f"transaction {tx_id} is not in block {block['blockID']}")
    for tx in transactions:
        if is_contract(tx) and any(item.get("contractRet") == "SUCCESS"
                                   for item in tx.get("ret", [])):
            return tx
    raise RuntimeError("block has no successful Create/TriggerSmartContract transaction")


def receipt_fixture(info, header, tx_id):
    if (info.get("id") != tx_id or info.get("blockNumber") != header["number"] or
            info.get("blockTimeStamp") != header["timestamp"]):
        raise ValueError("missing receipt or wrong transaction/block identity")
    receipt = info.get("receipt", {})
    if not receipt.get("result"):
        raise ValueError("missing VM execution result in transaction receipt")
    logs = []
    for log in info.get("log", []):
        logs.append({
            "address": log.get("address", ""),
            "topics": log.get("topics", []),
            "data": log.get("data", ""),
        })
    return {
        "fee": info.get("fee", 0),
        "netUsage": receipt.get("net_usage", 0),
        "netFee": receipt.get("net_fee", 0),
        "energyUsage": receipt.get("energy_usage", 0),
        "energyFee": receipt.get("energy_fee", 0),
        "originEnergyUsage": receipt.get("origin_energy_usage", 0),
        "energyUsageTotal": receipt.get("energy_usage_total", 0),
        **({"energyPenaltyTotal": receipt["energy_penalty_total"]}
           if "energy_penalty_total" in receipt and "energy_usage_total" in receipt else {}),
        "result": receipt["result"],
        "contractResult": info.get("contractResult", []),
        "contractAddress": info.get("contract_address", ""),
        "logs": logs,
    }


def save_bulk_receipts(payload, block, output):
    rows = json.loads(payload)
    txs, header = block["transactions"], header_fixture(block)
    if not isinstance(rows, list) or len(rows) != len(txs) or not rows:
        raise ValueError("one ordered receipt per block transaction required")
    seen = set()
    for i, (row, tx) in enumerate(zip(rows, txs)):
        tx_id = hashlib.sha256(bytes.fromhex(tx["raw_data_hex"])).hexdigest()
        if (not isinstance(row, dict) or row.get("id") != tx_id or tx["txID"] != tx_id or tx_id in seen or
                row.get("blockNumber") != header["number"] or row.get("blockTimeStamp") != header["timestamp"]
                or not isinstance(row.get("receipt"), dict)):
            raise ValueError(f"bulk receipt at index {i} differs from the block")
        seen.add(tx_id)
    dest = Path(output).with_suffix(".receipts.json.gz")
    digest = hashlib.sha256(payload).hexdigest()
    if dest.exists():
        with gzip.open(dest, "rb") as source:
            if hashlib.sha256(source.read((32 << 20) + 1)).hexdigest() != digest:
                raise ValueError("different receipt companion already exists; choose another --output")
    else:
        with dest.open("xb") as raw, gzip.GzipFile(filename="", fileobj=raw, mode="wb", mtime=0) as z:
            z.write(payload)
    return digest


def load_prestate(path):
    if not path:
        return None
    with open(path) as source:
        value = json.load(source)
    # Accept either the direct PreState schema or a wrapper produced by a capture tool.
    if "prestate" in value and isinstance(value["prestate"], dict):
        value = value["prestate"]
    if not isinstance(value, dict) or not isinstance(value.get("accounts"), dict):
        raise ValueError("prestate must contain an accounts object")
    return value


def load_json_object(path, description):
    with open(path) as source:
        value = json.load(source)
    if not isinstance(value, dict):
        raise ValueError(f"{description} must be a JSON object")
    return value


def load_storage_writes(path, tx_id):
    value = load_json_object(path, "storage writes")
    # Accept a direct address -> slot -> value map, a txID -> map capture, or a wrapper
    # containing `storageWrites` so the java-tron oracle output can be passed through.
    if "storageWrites" in value and isinstance(value["storageWrites"], dict):
        value = value["storageWrites"]
    elif tx_id in value and isinstance(value[tx_id], dict):
        value = value[tx_id]
    if not all(isinstance(slots, dict) for slots in value.values()):
        raise ValueError("storage writes must map addresses to slot/value objects")
    return value


def check_dynamic_inputs(checkpoint, parent, receipt, compare_vm, compare_bill):
    penalty = receipt.get("energyPenaltyTotal")
    if checkpoint is None:
        if compare_vm or (compare_bill and penalty is not None and penalty > 0):
            raise ValueError("dynamic energy comparison requires a parent checkpoint")
        return
    if checkpoint.get("number") != parent["number"] or checkpoint.get("blockID", "").lower().removeprefix("0x") != parent["blockID"]:
        raise ValueError("dynamic energy checkpoint does not identify the requested parent")
    if (compare_vm or compare_bill) and (penalty is None or not 0 <= penalty <= receipt["energyUsageTotal"]):
        raise ValueError("dynamic energy comparison requires an explicit valid receipt penalty")
    params, contracts = checkpoint.get("params"), checkpoint.get("contracts")
    if not isinstance(params, dict) or any(type(params.get(k)) is not int for k in ("currentCycle", "threshold", "increaseFactor", "maxFactor")):
        raise ValueError("dynamic energy checkpoint missing numeric governance parameters")
    if not isinstance(contracts, dict) or not contracts or any(
            not isinstance(st, dict) or any(type(st.get(k)) is not int for k in ("energyUsage", "energyFactor", "updateCycle"))
            for st in contracts.values()):
        raise ValueError("dynamic energy checkpoint missing explicit contract states")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--block", type=int, help="mainnet block number (default: latest)")
    parser.add_argument("--tx-id", help="selected contract transaction id")
    parser.add_argument("--prestate", help="archive PreState JSON for the selected contract")
    parser.add_argument("--chainstate", help="archive ChainState JSON for the selected block parent")
    parser.add_argument("--dynamic-energy", help="parent-height checkpoint of active TIP-491 globals and all accessed ContractStates")
    parser.add_argument("--compare-vm-energy", action="store_true", help="compare VM total and penalty only (requires --dynamic-energy)")
    parser.add_argument("--include-block-receipts", action="store_true",
                        help="also pin the complete gettransactioninfobyblocknum response beside the fixture")
    parser.add_argument("--storage-writes", help="java-tron/state-trace storage delta JSON")
    parser.add_argument("--require-known-storage", action="store_true",
                        help="reject unprovided storage reads even in a reconstructed (partial) prestate")
    parser.add_argument("--compare-energy", action="store_true",
                        help="enable energy comparison (requires a matching ChainState)")
    parser.add_argument("--compare-base-energy", action="store_true",
                        help="compare VM energy to on-chain total minus its explicitly captured penalty")
    parser.add_argument("--output", default=DEFAULT_OUTPUT, help="fixture output (default: staging file under .cache)")
    args = parser.parse_args()

    block = call("getnowblock", {}) if args.block is None else call("getblockbynum", {"num": args.block})
    selected = select_transaction(block, args.tx_id)
    tx_id = selected["txID"]
    header = header_fixture(block)
    if args.block is not None and header["number"] != args.block:
        raise ValueError("wrong block returned")
    parent = header_fixture(call("getblock", {"id_or_num": str(header["number"] - 1), "detail": False}))
    if parent["number"] != header["number"] - 1 or parent["blockID"] != header["parentHash"]:
        raise ValueError("parent/target mismatch")
    info = call("gettransactioninfobyid", {"value": tx_id})
    receipt = receipt_fixture(info, header, tx_id)
    if (args.compare_base_energy or args.compare_vm_energy) and ("energyPenaltyTotal" not in receipt or
            not 0 <= receipt["energyPenaltyTotal"] <= receipt["energyUsageTotal"]):
        raise ValueError("missing or invalid dynamic penalty/total for base energy comparison")
    dynamic_energy = load_json_object(args.dynamic_energy, "dynamic energy") if args.dynamic_energy else None
    check_dynamic_inputs(dynamic_energy, parent, receipt, args.compare_vm_energy, args.compare_energy)
    prestate = load_prestate(args.prestate)
    chainstate = load_json_object(args.chainstate, "chainstate") if args.chainstate else None
    storage_writes = load_storage_writes(args.storage_writes, tx_id) if args.storage_writes else None
    if args.compare_energy and (not prestate or not prestate["accounts"] or not chainstate or
                                not chainstate.get("accounts")):
        raise ValueError("--compare-energy requires non-empty account and resource snapshots")
    for name, state in (("prestate", prestate), ("chainstate", chainstate)):
        if state is None:
            continue
        if name != "prestate" or args.compare_energy or "number" in state or "blockID" in state:
            if state.get("number") != parent["number"] or state.get("blockID", "").lower().removeprefix("0x") != parent["blockID"]:
                raise ValueError(f"{name} does not identify the requested parent block")
    fixture = {
        "schemaVersion": 1,
        "network": "mainnet",
        "capturedAt": datetime.now(timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z"),
        "source": {
            "endpoint": BASE,
            "blockNumber": block.get("block_header", {}).get("raw_data", {}).get("number", 0),
            "blockID": block.get("blockID", ""),
            "selectedTxID": tx_id,
            "note": "ret entries are preserved for canonical txTrieRoot; execution requires historical PreState",
        },
        "parentHeader": parent,
        "block": block_fixture(block),
        "receipts": {tx_id: receipt},
        "scope": {
            "contractTxIDs": [tx_id],
            "compareBaseEnergy": args.compare_base_energy,
            "compareEnergy": args.compare_energy,
            "compareVMEnergy": args.compare_vm_energy,
            "compareReturn": bool(info.get("contractResult")),
            "compareLogs": True,  # protobuf JSON omits a known-empty list of logs
            "compareStorage": storage_writes is not None,
            "requireKnownStorage": args.require_known_storage,
        },
    }
    if prestate is not None:
        fixture["prestate"] = prestate
    if dynamic_energy is not None:
        fixture["dynamicEnergy"] = dynamic_energy
    if chainstate is not None:
        fixture["chainstate"] = chainstate
    if storage_writes is not None:
        fixture["receipts"][tx_id]["storageWrites"] = storage_writes
    os.makedirs(os.path.dirname(os.path.abspath(args.output)), exist_ok=True)
    if args.include_block_receipts:
        endpoint = "gettransactioninfobyblocknum"
        body = call_bytes(endpoint, {"num": header["number"]})
        fixture["receiptArchiveSHA256"] = save_bulk_receipts(body, block, args.output)
        fixture["source"]["bulkReceiptEndpoint"] = f"{BASE}/{endpoint}"
    with open(args.output, "w") as destination:
        json.dump(fixture, destination, indent=2)
        destination.write("\n")
    print(f"wrote {args.output}: block {fixture['block']['number']}, tx {tx_id}")
    if prestate is None:
        print("warning: no historical prestate supplied; root is verifiable, execution scope is not expected to pass")


if __name__ == "__main__":
    main()
