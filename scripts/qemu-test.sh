#!/usr/bin/env bash
#
# qemu-test.sh — run the tests in internal/qemutest with BlueZ in a virtual machine.
#
# The first run downloads BlueZ, D-Bus, and their libraries from Debian into .qemu, about 9 MB. Delete
# .qemu to get newer versions. The VM is x86-64, because only that Debian kernel has virtual Bluetooth
# controllers. Needs curl, qemu-system-x86_64, qemu-test, and either dpkg-deb or bsdtar.
#
# Usage:
#   scripts/qemu-test.sh [qemu-test VM flags...] [-- go test flags...]
#   scripts/qemu-test.sh -kvm on -- -run TestNotify -v

set -euo pipefail

cd "$(dirname "$0")/.."

readonly MIRROR=https://deb.debian.org/debian SUITE=trixie
packages=(
	bluez bluez-test-tools dbus-daemon libapparmor1 libasound2t64 libatomic1 libaudit1 libbz2-1.0 libc6 libcap-ng0
	libcap2 libdbus-1-3 libdw1t64 libelf1t64 libexpat1 libglib2.0-0t64 liblzma5 libpcre2-8-0 libselinux1
	libsystemd0 libudev1 libzstd1 zlib1g
)
modules=(hci_vhci cmac ecb ecdh_generic algif_hash algif_skcipher uhid)

sha256() {
	if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1
}

extract() { # package directory
	if command -v dpkg-deb >/dev/null; then
		dpkg-deb --extract "$1" "$2"
	else
		bsdtar -xOf "$1" 'data.tar*' | bsdtar -xf - -C "$2"
	fi
}

# download makes a directory with the packages' files.
download() {
	local tmp=.qemu/tmp name file sum
	rm -rf "$tmp"
	mkdir -p "$tmp"/root/{dev,etc,proc,run,sys,tmp,usr/lib,usr/lib64,var/lib}
	ln -s usr/lib usr/lib64 "$tmp/root/"
	mkdir -p "$tmp/debs"
	echo 'root:x:0:0:root:/root:/bin/sh' >"$tmp/root/etc/passwd"
	echo 'root:x:0:' >"$tmp/root/etc/group"
	curl -fsSL --retry 3 "$MIRROR/dists/$SUITE/main/binary-amd64/Packages.gz" | gzip -dc >"$tmp/Packages"
	for name in "${packages[@]}"; do
		read -r file sum < <(awk -v name="$name" '
			$1 == "Package:" { found = $2 == name }
			found && $1 == "Filename:" { file = $2 }
			found && $1 == "SHA256:" { sum = $2 }
			END { print file, sum }' "$tmp/Packages")
		if [[ -z "$file" || -z "$sum" ]]; then
			echo "Debian $SUITE has no package $name" >&2
			return 1
		fi
		echo "downloading $(basename "$file")"
		curl -fsSL --retry 3 -o "$tmp/debs/$name.deb" "$MIRROR/$file"
		if [[ "$(sha256 "$tmp/debs/$name.deb")" != "$sum" ]]; then
			echo "$name has the wrong checksum" >&2
			return 1
		fi
		extract "$tmp/debs/$name.deb" "$tmp/root"
	done
	mv "$tmp/root" .qemu/root
	rm -rf "$tmp"
}

[[ -d .qemu/root ]] || download

# On a Linux host, symbolic links work only in a read-only share.
flags=(-cwd none -share "$PWD/.qemu/root:/bluez:ro")
for m in "${modules[@]}"; do
	flags+=(-module "$m")
done
while [[ $# -gt 0 && "$1" != -- ]]; do
	flags+=("$1")
	shift
done
[[ $# -eq 0 ]] || shift
qemu-test test -os linux -arch amd64 "${flags[@]}" -- -tags qemu -timeout 3m "$@" ./internal/qemutest
