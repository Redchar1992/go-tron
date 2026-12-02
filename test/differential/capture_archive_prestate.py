#!/usr/bin/env python3
"""Capture a historical PreState from an EVM-compatible TRON archive endpoint.

TronGrid's public JSON-RPC currently accepts only the ``latest`` tag. This helper therefore
requires an explicit archive URL and defaults to the parent block number (never ``latest``),
so an operator cannot accidentally create a fixture from the wrong height. It uses standard
JSON-RPC methods:

* ``eth_getBalance(address, blockTag)`` (TRX/sun quantity),
* ``eth_getCode(address, blockTag)``, and
* ``eth_getStorageAt(address, slot, blockTag)``.

Storage slots must be supplied explicitly because discovering every slot touched by arbitrary
TVM bytecode needs a trace/state-diff endpoint. The output is the Go ``replay.PreState`` schema
and includes the captured parent height/id for SignoffContractBlock's alignment check.

Example::

    python3 test/differential/capture_archive_prestate.py \
      --rpc https://archive.example/jsonrpc --block 86495207 \
      --block-id 000000... --address 4189... \
      --address 41a614... --slot 41a614...:9394... \
      --slot 41a614...:c78c... --output prestate.json

The archive endpoint and slot list are deliberately explicit; this script does not claim that a
latest-state response is historical evidence.
"""

import argparse
import json
import os
import re
import subprocess
from urllib.parse import urlsplit
from datetime import datetime, timezone


def rpc_call(endpoint, method, params):
    request = {"jsonrpc": "2.0", "id": 1, "method": method, "params": params}
    result = subprocess.run([
        "curl", "-fsS", "--max-time", "60", "-X", "POST", endpoint,
        "-H", "Content-Type: application/json", "-d", json.dumps(request),
    ], stdout=subprocess.PIPE)
    if result.returncode:
        raise RuntimeError(f"{method}: curl exited with status {result.returncode}")
    response = json.loads(result.stdout)
    if response.get("error"):
        raise RuntimeError(f"{method} failed: {response['error']}")
    if "result" not in response:
        raise RuntimeError(f"{method} returned no result: {response}")
    return response["result"]


def normalize_address(value):
    value = value.removeprefix("0x").removeprefix("0X").lower()
    if not re.fullmatch(r"41[0-9a-f]{40}", value):
        raise ValueError(f"TRON address must be 21-byte 41-prefixed hex: {value}")
    return value


def evm_address(address):
    return "0x" + normalize_address(address)[2:]


def word(value):
    if not isinstance(value, str) or not re.fullmatch(r"(?:0[xX])?[0-9a-fA-F]{1,64}", value):
        raise ValueError(f"missing or invalid 256-bit storage word: {value!r}")
    return value.removeprefix("0x").removeprefix("0X").lower().zfill(64)


def quantity(value, description):
    if not isinstance(value, str) or not re.fullmatch(r"0[xX][0-9a-fA-F]+", value):
        raise ValueError(f"{description} is not a JSON-RPC quantity: {value!r}")
    return int(value, 16)


def check_anchor(endpoint, number, expected_id):
    expected_id = expected_id.removeprefix("0x").removeprefix("0X").lower()
    if not re.fullmatch(r"[0-9a-f]{64}", expected_id):
        raise ValueError("expected a 32-byte canonical block id")
    header = rpc_call(endpoint, "eth_getBlockByNumber", [hex(number), False])
    if (not isinstance(header, dict) or quantity(header.get("number"), "block number") != number
            or header.get("hash", "").lower() != "0x" + expected_id):
        raise ValueError(f"archive does not report the expected block at height {number}")
    return expected_id


def parse_slot(value):
    try:
        address, slot = value.split(":", 1)
    except ValueError as error:
        raise ValueError(f"--slot must be ADDRESS:SLOT, got {value!r}") from error
    return normalize_address(address), word(slot)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--rpc", required=True, help="historical JSON-RPC endpoint")
    parser.add_argument("--block", required=True, type=int, help="parent block number")
    parser.add_argument("--block-id", required=True, help="canonical parent block id")
    parser.add_argument("--address", action="append", required=True,
                        help="41-prefixed account/contract address (repeatable)")
    parser.add_argument("--slot", action="append", default=[],
                        help="storage slot as ADDRESS:SLOT (repeatable)")
    parser.add_argument("--output", required=True, help="PreState JSON output path")
    args = parser.parse_args()

    if args.block < 0:
        parser.error("--block must be non-negative")
    block_id = check_anchor(args.rpc, args.block, args.block_id)
    tag = hex(args.block)
    addresses = [normalize_address(value) for value in args.address]
    slots = {}
    for value in args.slot:
        address, slot = parse_slot(value)
        if address not in addresses:
            addresses.append(address)
        slots.setdefault(address, []).append(slot)

    accounts = {}
    for address in addresses:
        evm = evm_address(address)
        balance = quantity(rpc_call(args.rpc, "eth_getBalance", [evm, tag]),
                           f"balance for {address}")
        code = rpc_call(args.rpc, "eth_getCode", [evm, tag])
        if not isinstance(code, str) or not re.fullmatch(r"0x(?:[0-9a-fA-F]{2})*", code):
            raise ValueError(f"missing or invalid bytecode for {address}")
        code = code[2:].lower()
        storage = {}
        for slot in sorted(set(slots.get(address, []))):
            value = rpc_call(args.rpc, "eth_getStorageAt", [evm, "0x" + slot, tag])
            value = word(value)
            # A zero slot is retained when explicitly requested: absence versus zero is not
            # observable in the TVM and retaining it makes the requested coverage auditable.
            storage[slot] = value
        accounts[address] = {"balance": balance, "code": code, "storage": storage}

    # Detect a change of canonical fork while the number-tagged calls were in flight.
    check_anchor(args.rpc, args.block, block_id)
    fixture = {
        "number": args.block,
        "blockID": block_id,
        "capturedAt": datetime.now(timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z"),
        "source": {"host": urlsplit(args.rpc).hostname, "blockTag": tag,
                   "note": "historical archive JSON-RPC; storage slots explicitly requested"},
        "accounts": accounts,
    }
    os.makedirs(os.path.dirname(os.path.abspath(args.output)), exist_ok=True)
    with open(args.output, "w") as destination:
        json.dump(fixture, destination, indent=2)
        destination.write("\n")
    print(f"wrote {args.output}: parent #{args.block}, accounts={len(accounts)}, slots={sum(len(v) for v in slots.values())}")


if __name__ == "__main__":
    main()
