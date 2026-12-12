"""Proof boundaries for first-day token holders and ordered transfers."""
import unittest

import capture_holder_ledger as ledger


class FirstDayTest(unittest.TestCase):
    def test_first_day_requires_closed_nonempty_history(self):
        holder = "TReq22Kb7MsYQrjwjqvjBdmCDEXJZcc4aS"
        day = 1790121600
        row = dict(to=holder, value="862070000",
                   block_timestamp=day * 1000, token_info=dict(address=ledger.TOKEN, decimals=6),
                   transaction_id="34"*32, type="Transfer")
        row["from"] = "THkACNWEzcmQKotSkEKYvNETEWeavsjWpK"

        def history(n=1, **change):
            rows = [dict(row, transaction_id=f"{i:064x}", **change) for i in range(n)]
            return dict(success=True, data=rows, meta=dict(page_size=n))
        for n in [1, 2, 4]:
            self.assertEqual(len(ledger.first_day_rows(history(n), holder, day)), n)
        for stamp in [day*1000, day*1000+1, (day+86400)*1000-1]:
            ledger.first_day_rows(history(block_timestamp=stamp), holder, day)
        for stamp in [day*1000-1, (day+86400)*1000, (day+86400)*1000+1]:
            with self.assertRaises(ValueError):
                ledger.first_day_rows(history(block_timestamp=stamp), holder, day)
        for obj in [history(0), history(5), history(6), history(to=row["from"]),
                    history(type="Approval"), history(token_info=dict(address=holder, decimals=6)),
                    history(value="-1"), dict(history(), success=False),
                    dict(history(), meta=dict(page_size=1, fingerprint="more")),
                    dict(history(), meta=dict(page_size=1, links=dict(next="more"))),
                    dict(history(), meta=dict(page_size=True)),
                    dict(history(), meta=dict(page_size=2))]:
            with self.assertRaises(ValueError):
                ledger.first_day_rows(obj, holder, day)

    def test_one_millisecond_and_duplicate_events_do_not_reconcile(self):
        src, dst = "ab"*20, "cd"*20
        tx = "01"*32
        row = (8, 90000, "block", 3, 9, tx, src, dst, 75)
        event = dict(sender="41"+src, recipient="41"+dst, txID=tx, amount="75", timestamp=90000000)
        end = 172800
        ledger.reconcile_first_day("41"+dst, [event], [row], end)
        for events in [[], [event, event], [dict(event, timestamp=89999999)],
                       [dict(event, timestamp=90000001)], [dict(event, txID="02"*32)]]:
            with self.assertRaises(ValueError):
                ledger.reconcile_first_day("41"+dst, events, [row], end)


class SignedSeriesTest(unittest.TestCase):
    def test_target_activity_never_initializes_a_balance(self):
        # Opening 90, plus a pre-target credit of 10. No later event can
        # provision the sender or dictate the amount of either transfer.
        import capture_ordered_transfers as batch

        sender, recipient = ("41" + b * 20 for b in ("ab", "cd"))
        manifest = dict(dayStart=100, holders=[dict(hex=sender, opening="90"),
                                             dict(hex=recipient, opening="0")])
        funding = dict(cases=[dict(owner=sender, balances=[dict(balance=12)])])
        for amount in (99, 100, 101):
            f = dict(block=dict(number=8, transactions=[dict(txID="t1"), dict(txID="t2")]),
                     prestate=dict(accounts={batch.CONTRACT: {"storage": {}}}), receipts={},
                     scope=dict(contractTxIDs=[]))
            calls = [(0, "t1", sender, recipient, 40), (1, "t2", sender, recipient, amount-40)]
            logs = ("height,timestampSeconds,from,to,rawAmount\n"
                    f"6,99,{'ee'*20},{sender[2:]},1000\n"
                    f"7,101,{'ee'*20},{sender[2:]},10\n"
                    f"8,104,{'ee'*20},{sender[2:]},1000\n"
                    f"9,107,{'ee'*20},{sender[2:]},1000\n").encode()
            if amount == 101:
                with self.assertRaises(OverflowError):
                    batch.attach(f, calls, manifest, logs, funding)
                continue
            batch.attach(f, calls, manifest, logs, funding)
            writes = f["receipts"]
            def balances(words):
                return [int(words[batch.slot(a, 0)], 16) for a in (sender, recipient)]
            self.assertEqual(balances(f["prestate"]["accounts"][batch.CONTRACT]["storage"]), [100, 0])
            self.assertEqual(balances(writes["t1"]["storageWrites"][batch.CONTRACT]), [60, 40])
            self.assertEqual(balances(writes["t2"]["storageWrites"][batch.CONTRACT]), [100-amount, amount])
            self.assertEqual(list(writes["t2"]), ["storageWrites"])
