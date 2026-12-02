#!/usr/bin/env python3
"""Build this package's two service values from Reflect's JSON start request."""

import json
import sys


request = json.load(sys.stdin)
if request["version"] != 1 or request["phase"] != "start":
    sys.exit("Expected a version 1 start request")

if sys.argv[1] == "style":
    value = request["config"]["style"]
elif sys.argv[1] == "prompt":
    style = request["dependencies"]["review.style"]
    value = f"Give a {style} code review and cite the lines that support each finding."
else:
    sys.exit("Unknown service")
json.dump(value, sys.stdout)
