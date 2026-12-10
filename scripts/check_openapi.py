#!/usr/bin/env python3
"""Validate the generated OpenAPI contract in CI."""
import json
import sys

from openapi_spec_validator import validate

path = sys.argv[1] if len(sys.argv) > 1 else "openapi.json"
with open(path, encoding="utf-8") as fh:
    spec = json.load(fh)

validate(spec)
if spec.get("openapi") != "3.0.3":
    raise SystemExit(f"unexpected OpenAPI version: {spec.get('openapi')!r}")
if len(spec.get("paths", {})) < 80:
    raise SystemExit("suspiciously small OpenAPI path set")

print(f"OpenAPI {spec['openapi']}: {len(spec['paths'])} paths, valid")
