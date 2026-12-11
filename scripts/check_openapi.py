#!/usr/bin/env python3
"""Validate an offline or token-filtered OpenAPI contract."""

import argparse
import json
from collections import defaultdict

from openapi_spec_validator import validate


def check(spec, expected):
    validate(spec)
    if spec.get("openapi") != "3.0.3":
        raise SystemExit(f"unexpected OpenAPI version: {spec.get('openapi')!r}")
    paths = spec["paths"]
    if expected is None and len(paths) < 80:
        raise SystemExit("suspiciously small offline OpenAPI path set")

    actions = set()
    plans = defaultdict(dict)
    for path, methods in paths.items():
        action = methods.get("post", {}).get("x-action")
        if action is None:
            continue
        name = action["id"]
        workflow, verb = name.rsplit(".", 1)
        if path != f"/workflows/{workflow}/actions/{verb}" or name in actions:
            raise SystemExit(f"unexpected action route: {path}")
        actions.add(name)
        if action["preflight"]:
            plans[f"/workflows/{workflow}/plans"][name] = action["input_schema"]

    if expected is not None and actions != expected:
        raise SystemExit(f"action scope differs: {sorted(actions ^ expected)}")
    if {p for p in paths if p.endswith("/plans")} != plans.keys():
        raise SystemExit("preflight routes differ from the visible write actions")
    for path, inputs in plans.items():
        content = paths[path]["post"]["requestBody"]["content"]
        variants = content["application/json"]["schema"]["oneOf"]
        observed = set()
        for variant in variants:
            props = variant["properties"]
            verb, name = props["action"]["enum"]
            if (name in observed or name not in inputs or name.rsplit(".", 1)[1] != verb
                    or props["input"] != inputs[name] or set(variant["required"]) != {"action", "input"}):
                raise SystemExit(f"invalid preflight action or input schema in {path}")
            observed.add(name)
        if observed != inputs.keys():
            raise SystemExit(f"missing preflight input variant in {path}")
    print(f"OpenAPI {spec['openapi']}: {len(paths)} paths, {len(actions)} actions, valid")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("path", nargs="?", default="openapi.json")
    parser.add_argument("--expect-actions", help="exact comma-separated grants visible under the current policy")
    args = parser.parse_args()
    expected = None if args.expect_actions is None else set(filter(None, args.expect_actions.split(",")))
    with open(args.path, encoding="utf-8") as fh:
        check(json.load(fh), expected)
