"""Independent, position-by-position Java vs Go comparison for verified bundles."""
import json

from checkpoint_target import SHA256, check, digest, require


def canonical(value):
    # In particular, Python's True == 1 and 0 == 0.0 must not pass.
    return json.dumps(value, sort_keys=True, separators=(",", ":"), allow_nan=False)


def compare_transactions(report, target, evidence, exit_code, diagnostic=""):
    ids = target.manifest["txIDs"]
    require(report, targetSHA256=target.pin, recipeSHA256=target.recipe_pin,
            blockNumber=target.tips["child"]["number"], blockID=target.tips["child"]["blockID"],
            parentID=target.tips["parent"]["blockID"], blockTransactions=len(ids))
    rows = report.get("transactions", [])
    check(isinstance(rows, list) and len(evidence.expected) == len(ids), "invalid receipt sequence")
    changes, transactions = [], []
    vm_checked = vm_matched = matched = 0
    rejected = report.get("rejectedIndex")
    if rejected is not None:
        check(exit_code != 0 and type(rejected) is int and 0 <= rejected < len(ids),
              "invalid rejection position")
    unapplied = exit_code != 0 and report.get("acceptedTransactions") == 0
    if unapplied or rejected is not None:
        # A missing property before transaction processing is a block
        # rejection, not evidence against the transaction at index zero.
        check(not rows, "cannot credit a rolled-back execution prefix")
        changes.append(dict(index=rejected, txID=ids[rejected] if rejected is not None else None,
                            field="execution", got=diagnostic or "REJECTED",
                            want="INCLUDED" if rejected is not None else "APPLIED", source="signedBlock"))
    for i, expected in enumerate(evidence.expected):
        require(expected, index=i, txID=ids[i])
        if i >= len(rows):
            break  # never give a failed, rolled-back prefix execution credit
        actual = rows[i]
        check(isinstance(actual, dict), f"malformed Go observation at {i}")
        fields = []
        for name, want in expected.items():
            if name not in actual or canonical(actual[name]) != canonical(want):
                fields.append(name)
                changes.append(dict(index=i, txID=ids[i], field=name, got=actual.get(name),
                                    missing=name not in actual, want=want, source="java"))
        transactions.append(dict(index=i, txID=ids[i], state=expected["state"],
                                 matched=not fields, differingFields=fields))
        matched += not fields
        if expected["state"] != "NATIVE":
            vm_checked += 1
            vm_matched += not fields
    if len(rows) != len(ids) and not unapplied and rejected is None:
        i = len(rows) if len(rows) < len(ids) else None
        changes.append(dict(index=i, txID=ids[i] if i is not None else None,
                            field="transactionCount", got=len(rows), want=len(ids), source="signedBlock"))
    # The native child and HTTP comparisons have a different scope. Keep
    # their first mismatching key/value even if gotron exited nonzero.
    positions = {txid: i for i, txid in enumerate(ids)}
    for item in report.get("divergences", []):
        txid = item["txID"]
        changes.append(dict(index=positions.get(txid), txID=txid, field=item["field"], got=item["got"],
                            want=item["want"], source="nativeChild" if txid == "block" else "fixture"))
    if exit_code and not changes:
        changes.append(dict(index=None, txID=None, field="replay", got=diagnostic or "FAILED",
                            want="COMPLETED", source="execution"))
    changes.sort(key=lambda x: x["index"] if x["index"] is not None else len(ids))
    summary = dict(required=len(ids), checked=len(transactions), matched=matched,
                   vmRequired=target.manifest["receiptOracle"]["vmResults"], vmChecked=vm_checked,
                   vmMatched=vm_matched, childKeysRequired=report.get("childKeysRequired"),
                   childKeysChecked=report.get("childKeysChecked"), childKeysMatched=report.get("childKeysMatched"),
                   childKeysSHA256=report.get("childKeysSHA256"), differences=len(changes),
                   unverified=len(target.gaps))
    return dict(schemaVersion=1, **target.identity, inputs=evidence.identity, summary=summary,
                firstDifference=changes[0] if changes else None, differences=changes,
                unverifiedFields=target.gaps, transactions=transactions)


def check_comparison(diff):
    summary = diff["summary"]
    require(summary, checked=summary["required"], matched=summary["required"],
            vmChecked=summary["vmRequired"], vmMatched=summary["vmRequired"], differences=0)
    check(SHA256.fullmatch(summary["childKeysSHA256"] or ""), "missing child key-set commitment")


def normalized_report(report):
    # Only the directories change. Even the two read-set filenames must
    # match: each contains the digest of the entire uncompressed input.
    normalized = report.copy()
    for role in ("parentReadSet", "childReadSet"):
        normalized[role] = normalized[role].rsplit("/", 1)[-1]
    return normalized


def semantic_hash(report):
    return digest(canonical(normalized_report(report)).encode())


def repeat_difference(first, second):
    """Identify a changed report field even if all Java rows still match."""
    left, right = normalized_report(first), normalized_report(second)
    for key in sorted(left.keys() | right.keys()):
        if key not in left or key not in right or canonical(left[key]) != canonical(right[key]):
            return dict(index=None, txID=None, field=key, source="nativeReplay",
                        got=right.get(key), want=left.get(key))
