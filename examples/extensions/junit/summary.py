"""Summarize JUnit XML from a CI job without reading host files."""
import json
import sys
import xml.etree.ElementTree as ET


def summarize(xml):
    # Reports need no custom entities or external documents.
    if not isinstance(xml, str) or "<!DOCTYPE" in xml:
        raise ValueError
    report = ET.fromstring(xml)
    if report.tag not in ("testsuite", "testsuites"):
        raise ValueError

    total = failed = skipped = 0
    for case in report.iter("testcase"):
        total += 1
        if case.find("error") is not None or case.find("failure") is not None:
            failed += 1
        elif case.find("skipped") is not None:
            skipped += 1
    return {"total": total, "failed": failed, "skipped": skipped}


try:
    result = summarize(json.load(sys.stdin)["input"])
except (ValueError, ET.ParseError):
    print("Expected a JUnit report without a DTD", file=sys.stderr)
    sys.exit(2)
json.dump(result, sys.stdout)
