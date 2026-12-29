# Makes what a virtual machine starts from: Linux with the Docker of this image. All that is tugg's is
# not in it, but comes with each start on a disk of its own.
set -eu
here=$PWD
apk add -q --no-cache linux-virt mkinitfs e2fsprogs > /dev/null
version=$(ls /lib/modules)
echo 'features="base ext4 virtio"' > /tmp/mkinitfs.conf
mkinitfs -c /tmp/mkinitfs.conf -o /tmp/initramfs "$version" > /dev/null

# On arm64, Apple's framework wants the kernel as it is in memory, and Alpine has it packed.
packed=/boot/vmlinuz-virt
number() { od -An -tu4 -j "$1" -N 4 $packed | tr -d ' '; }
if [ "$(tail -c +5 $packed | head -c 4)" = zimg ]; then
	tail -c +$(($(number 8) + 1)) $packed | head -c "$(number 12)" | gunzip > /tmp/kernel
else
	cp $packed /tmp/kernel
fi

mkdir -p /tmp/root/proc /tmp/root/sys /tmp/root/dev /tmp/root/run /tmp/root/tmp /tmp/root/mnt
tar -c -C / bin etc lib root sbin usr var | tar -x -C /tmp/root
cat > /tmp/root/etc/inittab <<'I'
::sysinit:/bin/sh /etc/tugg
I
cat > /tmp/root/etc/tugg <<'I'
mountpoint -q /proc || mount -t proc proc /proc
mountpoint -q /dev || mount -t devtmpfs dev /dev
mount -t tmpfs run /run
exec > /dev/console 2>&1
cat /dev/vdc > /run/tugg
chmod 700 /run/tugg
/run/tugg machine
poweroff -f
I
size=$(($(du -sm /tmp/root | cut -f 1) * 5 / 4 + 64))
truncate -s ${size}M /tmp/disk
mke2fs -q -t ext4 -m 0 -d /tmp/root /tmp/disk
tar -czf "$here/linux.tar.gz" -C /tmp kernel initramfs disk
