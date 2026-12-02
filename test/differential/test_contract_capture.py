"""Offline capture guards: fixture identity and evidence, not network availability."""
import unittest
from unittest.mock import patch

import capture_archive_prestate as archive
import capture_contract_block as capture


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

    def test_archive_does_not_turn_missing_words_into_zero_or_truncate(self):
        for length in (63, 64):
            self.assertEqual(archive.word("f" * length), ("f" * length).zfill(64))
        for value in ("0x", "f" * 65, "zz", None):
            with self.subTest(value=value), self.assertRaises(ValueError):
                archive.word(value)
