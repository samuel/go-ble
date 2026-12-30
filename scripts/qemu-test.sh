#!/usr/bin/env bash
#
# qemu-test.sh — run the tests in internal/qemutest with BlueZ in a virtual machine.
#
# The first run makes .qemu/SUITE.tgz, a root image with the Debian packages in scripts/bluez.json. Delete
# it to get newer versions. SUITE is the Debian release that BlueZ comes from, trixie by default. The VM is
# x86-64, because only that Debian kernel has virtual Bluetooth controllers. Needs qemu-system-x86_64 and
# qemu-test v0.1.0 or later.
#
# Usage:
#   scripts/qemu-test.sh [qemu-test VM flags...] [-- go test flags...]
#   scripts/qemu-test.sh -mem 2G -- -run TestNotify -v
#   SUITE=forky scripts/qemu-test.sh

set -euo pipefail

cd "$(dirname "$0")/.."

readonly SUITE=${SUITE:-trixie} CONFIG=scripts/bluez.json
readonly IMAGE=.qemu/$SUITE.tgz
modules=(hci_vhci cmac ecb ecdh_generic algif_hash algif_skcipher uhid)

if [[ ! -f "$IMAGE" || "$CONFIG" -nt "$IMAGE" ]]; then
	mkdir -p .qemu
	sed "s/\"suite\": \"trixie\"/\"suite\": \"$SUITE\"/" "$CONFIG" >".qemu/$SUITE.json"
	qemu-test bundle -config ".qemu/$SUITE.json" -o "$IMAGE" -refresh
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
