"""Offline capture guards: fixture identity and evidence, not network availability."""
import gzip
import hashlib
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

import capture_archive_prestate as archive
import capture_contract_block as capture
import capture_holder_ledger as ledger
import capture_internal_actions as actions
import capture_transaction_index as tx_index
from urllib.parse import parse_qs, urlsplit


class CaptureTest(unittest.TestCase):
    def test_receipt_projection_is_tied_to_the_target(self):
        header = {"number": 20, "timestamp": 60000}
        tx_id = "ab" * 32
        info = {"id": tx_id, "blockNumber": 20, "blockTimeStamp": 60000,
                "receipt": {"result": "REVERT", "energy_usage_total": 100,
                            "energy_penalty_total": 0}, "result": "FAILED"}
        projected = capture.receipt_fixture(info, header, tx_id)
        self.assertEqual((projected["result"], projected["energyPenaltyTotal"], projected["logs"]),
                         ("REVERT", 0, []))
        for change in ({"id": ""}, {"blockNumber": 19}, {"blockNumber": 21},
                       {"blockTimeStamp": 59999}, {"blockTimeStamp": 60001}, {"receipt": {}}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                capture.receipt_fixture({**info, **change}, header, tx_id)
        del info["receipt"]["energy_penalty_total"]
        self.assertNotIn("energyPenaltyTotal", capture.receipt_fixture(info, header, tx_id))

    def test_bulk_companion_requires_exact_order_and_preserves_source(self):
        ids = [hashlib.sha256(bytes([i])).hexdigest() for i in (1, 2)]
        block = {"blockID": "ab"*32, "block_header": {"raw_data": {"number": 8, "timestamp": 9}},
                 "transactions": [{"txID": t, "raw_data_hex": f"{i:02x}"} for i, t in enumerate(ids, 1)]}
        rows = [{"id": t, "blockNumber": 8, "blockTimeStamp": 9, "receipt": {}} for t in ids]
        with tempfile.TemporaryDirectory() as d:
            output = Path(d)/"block.json"
            for bad in (rows[:1], rows[::-1], rows+[rows[0]], [rows[0],rows[0]]):
                with self.assertRaises(ValueError):
                    capture.save_bulk_receipts(json.dumps(bad).encode(), block, output)
            payload = json.dumps(rows).encode()
            self.assertEqual(capture.save_bulk_receipts(payload, block, output), hashlib.sha256(payload).hexdigest())
            self.assertEqual(gzip.decompress(output.with_suffix(".receipts.json.gz").read_bytes()), payload)
            with self.assertRaises(ValueError):
                capture.save_bulk_receipts(payload+b" ", block, output)

    def test_dynamic_inputs_do_not_substitute_receipt_or_implicit_zero(self):
        parent = {"number": 20, "blockID": "ab" * 32}
        receipt = {"energyUsageTotal": 12, "energyPenaltyTotal": 3}
        state = {**parent, "params": dict.fromkeys(("currentCycle", "threshold", "increaseFactor", "maxFactor"), 0),
                 "contracts": {"41" + "00" * 20: {"energyUsage": 0, "energyFactor": 0, "updateCycle": 0}}}
        capture.check_dynamic_inputs(state, parent, receipt, True, False)
        for invalid in (None, {**state, "number": 19}, {**state, "number": 21},
                        {**state, "blockID": "cd"*32}, {**state, "params": {}},
                        {**state, "contracts": {"a": {"energyUsage": 0}}}):
            with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                capture.check_dynamic_inputs(invalid, parent, receipt, True, False)
        with self.assertRaises(ValueError):
            capture.check_dynamic_inputs(state, parent, {"energyUsageTotal": 12}, False, True)
        with self.assertRaises(ValueError):
            capture.check_dynamic_inputs(None, parent, receipt, False, True)

    def test_archive_rejects_a_header_from_another_height_or_fork(self):
        expected = "ab" * 32
        for number, block_id, ok in ((19, expected, False), (20, expected, True),
                                     (21, expected, False), (20, "cd" * 32, False)):
            with self.subTest(number=number, block_id=block_id):
                result = {"number": hex(number), "hash": "0x" + block_id}
                with patch.object(archive, "rpc_call", return_value=result) as rpc:
                    if ok:
                        self.assertEqual(archive.check_anchor("mock", 20, expected), expected)
                    else:
                        with self.assertRaises(ValueError):
                            archive.check_anchor("mock", 20, expected)
                    rpc.assert_called_once_with("mock", "eth_getBlockByNumber", ["0x14", False])

    def test_holder_cache_rejects_errors_and_replays_without_network(self):
        rpc = {"jsonrpc": "2.0", "id": 1, "method": "eth_getLogs", "params": []}
        with tempfile.TemporaryDirectory() as d:
            cache = ledger.Cache(Path(d), False)
            with self.assertRaisesRegex(ValueError, "cache miss"):
                cache.read(ledger.RPC, rpc)
            cache.fetch = True
            for payload in (b'{"id":1,"error":{"code":1}}', b'{"id":1,"result":'):
                with patch.object(cache, "fetch_bytes", return_value=payload), self.assertRaises(ValueError):
                    cache.read(ledger.RPC, rpc)
                self.assertEqual(list(Path(d).iterdir()), [])
            with patch.object(cache, "fetch_bytes", return_value=b'{"id":1,"result":[]}'):
                self.assertEqual(cache.read(ledger.RPC, rpc), [])
            self.assertEqual(ledger.Cache(Path(d), False).read(ledger.RPC, rpc), [])

    def test_holder_ledger_refuses_incomplete_or_nontransfer_activity(self):
        block = {"number": 20, "timestamp": 60000, "transactions": [{"txID": "aa" * 32}]}
        row = {"block_number": 20, "block_timestamp": 60000, "event_name": "Transfer",
               "contract_address": ledger.TOKEN, "transaction_id": "aa" * 32}

        def reply(url):
            name = parse_qs(urlsplit(url).query)["event_name"][0]
            rows = [row] if name == "Transfer" else []
            return {"data": rows, "success": True, "meta": {"page_size": len(rows)}}

        checks = ledger.nontransfer_checks(Mock(read=reply), block, 0)
        self.assertEqual([c["count"] for c in checks], [1, 0, 0, 0, 0])
        for name, bad in (
                ("Transfer", {"data": [], "success": True, "meta": {"page_size": 0}}),
                ("Transfer", {"data": [{**row, "block_number": 19}], "success": True, "meta": {"page_size": 1}}),
                ("Transfer", {"data": [{**row, "block_number": 21}], "success": True, "meta": {"page_size": 1}}),
                ("Issue", {"data": [{}], "success": True, "meta": {"page_size": 1}}),
                ("Redeem", {"data": [], "success": True, "meta": {"page_size": 0, "fingerprint": "next"}}),
                ("Deprecate", {"data": [], "success": False, "meta": {"page_size": 0}}),
                ("DestroyedBlackFunds", {"data": [], "success": True, "meta": {}})):
            def invalid(url):
                return bad if parse_qs(urlsplit(url).query)["event_name"] == [name] else reply(url)
            with self.subTest(name=name, body=bad), self.assertRaises(ValueError):
                ledger.nontransfer_checks(Mock(read=invalid), block, 0)

    def test_archive_does_not_turn_missing_words_into_zero_or_truncate(self):
        for length in (63, 64):
            self.assertEqual(archive.word("f" * length), ("f" * length).zfill(64))
        for value in ("0x", "f" * 65, "zz", None):
            with self.subTest(value=value), self.assertRaises(ValueError):
                archive.word(value)

    def test_partial_action_stream_is_not_cached_as_empty(self):
        with tempfile.TemporaryDirectory() as td:
            c = actions.Capture(Path(td), True)
            with patch.object(actions, "fetch_sqd", return_value=b'{"header":{"number":10}}\n'):
                with self.assertRaisesRegex(ValueError, "partial"):
                    actions.stream(c, 10, 11)
            self.assertEqual(list(Path(td).iterdir()), [])

    def test_action_capture_obeys_advertised_backoff_without_retrying_denied_requests(self):
        with patch.object(actions.subprocess, "check_output", side_effect=[b"busy\n529|10", b"ok\n200|"]) as http:
            with patch.object(actions.time, "sleep") as sleep:
                self.assertEqual(actions.fetch_sqd(actions.query(10, 11)), b"ok")
                sleep.assert_called_once_with(10)
                self.assertEqual(http.call_count, 2)
        for status in (b"401|", b"429|60", b"529|120"):
            with self.subTest(status=status), patch.object(actions.subprocess, "check_output", return_value=b"error\n"+status) as http:
                with self.assertRaises(ValueError):
                    actions.fetch_sqd(actions.query(10, 11))
                self.assertEqual(http.call_count, 1)

    def test_transaction_index_refuses_foreign_or_misordered_positions_offline(self):
        raws = ["0a", "0b"]
        ids = [hashlib.sha256(bytes.fromhex(x)).hexdigest() for x in raws]
        block = dict(number=10, blockID="aa"*32, parentHash="bb"*32, timestamp=30,
                     transactions=[dict(txID=tid, rawDataHex=x) for tid, x in zip(ids, raws)])
        header = dict(number=10, hash=block["blockID"], parentHash=block["parentHash"], timestamp=30)
        rows = [dict(transactionIndex=i, hash=tid) for i, tid in enumerate(ids)]
        with tempfile.TemporaryDirectory() as td:
            cache = tx_index.Capture(Path(td), False)
            path = Path(td) / cache.key(tx_index.PORTAL, tx_index.query(10))
            for h, r, valid in ((header, rows, True), (header, rows[:1], False),
                                (header, rows[::-1], False), ({**header, "number": 11}, rows, False)):
                with self.subTest(rows=r, header=h):
                    path.write_text(json.dumps(dict(header=h, transactions=r)))
                    if valid:
                        self.assertEqual(tx_index.signed_positions(cache, block)["transactions"], rows)
                    else:
                        with self.assertRaises(ValueError):
                            tx_index.signed_positions(cache, block)
