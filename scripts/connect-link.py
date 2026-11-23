#!/usr/bin/env python3
"""Print the rai://connect link (or --url https://...?token=... string) for a
credential file made by `rai init` or `rai admin new-dataset`. Open the link
on the iPhone (AirDrop, Notes, Messages) and confirm, or paste it in the app;
the app stores the server and token and starts syncing.

The output contains the device token. Treat it like the credential file itself:
do not paste it into chats or tickets, and delete it from Notes after use.
"""
import argparse
import json
import sys
import urllib.parse

parser = argparse.ArgumentParser(description="Generate a mobile connection link from a credential file.")
parser.add_argument("credential_file", help="Path to the enrollment JSON file.")
parser.add_argument("--url", action="store_true", help="Print https://...?token=... instead of rai://connect?...")
args = parser.parse_args()

with open(args.credential_file, encoding="utf-8") as handle:
    package = json.load(handle)
enrollment = package.get("enrollment") or {}
base_url = (package.get("baseURL") or "").strip().rstrip("/")
token = (enrollment.get("token") or "").strip()
if not (base_url.startswith("https://") and token):
    sys.exit("credential file has no https baseURL or token")
if args.url:
    sep = "&" if "?" in base_url else "?"
    print(f"{base_url}{sep}" + urllib.parse.urlencode({"token": token}))
else:
    print("rai://connect?" + urllib.parse.urlencode({"url": base_url, "token": token}))
