#!/usr/bin/env bash
#
# qemu-test.sh — run the tests in internal/qemutest with BlueZ in a virtual machine.
#
# The first run makes .qemu/root.tgz, a root image with the Debian packages in scripts/bluez.json. Delete
# it to get newer versions. The VM is x86-64, because only that Debian kernel has virtual Bluetooth
# controllers. Needs qemu-system-x86_64 and qemu-test v0.1.0 or later.
#
# Usage:
#   scripts/qemu-test.sh [qemu-test VM flags...] [-- go test flags...]
#   scripts/qemu-test.sh -mem 2G -- -run TestNotify -v

set -euo pipefail

cd "$(dirname "$0")/.."

readonly CONFIG=scripts/bluez.json IMAGE=.qemu/root.tgz
modules=(hci_vhci cmac ecb ecdh_generic algif_hash algif_skcipher uhid)

if [[ ! -f "$IMAGE" || "$CONFIG" -nt "$IMAGE" ]]; then
	mkdir -p .qemu
	qemu-test bundle -config "$CONFIG" -o "$IMAGE" -refresh
fi

flags=(-cwd none -rootfs "$IMAGE")
for m in "${modules[@]}"; do
	flags+=(-module "$m")
done
while [[ $# -gt 0 && "$1" != -- ]]; do
	flags+=("$1")
	shift
done
[[ $# -eq 0 ]] || shift
qemu-test test -os linux -arch amd64 "${flags[@]}" -- -tags qemu -timeout 3m "$@" ./internal/qemutest
