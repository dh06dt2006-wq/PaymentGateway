#!/usr/bin/env bash
# Dựng WHMCS giả có cài module: stage.sh <gói module .zip> <thư mục mới>
set -euo pipefail
unzip -q "$1" -d "$2"
cp "$(dirname "$0")"/fake/*.php "$2/"
