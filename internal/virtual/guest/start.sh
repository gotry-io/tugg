# Prepares the machine for its Docker. What the kernel and its first file system have mounted
# already stays.
set -e
there() { mountpoint -q "$1" || { mkdir -p "$1"; mount -t "$2" "$2" "$1"; }; }
mount -o remount,rw /
there /proc proc
there /sys sysfs
there /dev/pts devpts
there /dev/shm tmpfs
there /tmp tmpfs
there /sys/fs/cgroup cgroup2
# A container with all rights gets these as they are here, and its command can run as anybody.
chmod 666 /dev/null /dev/zero /dev/full /dev/random /dev/urandom /dev/tty /dev/ptmx
# What Docker and the containers need of the kernel. Something that a kernel has built in, or does
# not know, is no module of it.
for m in virtio_net vsock vmw_vsock_virtio_transport overlay br_netfilter nf_nat nft_compat nft_nat \
	nft_masq nft_chain_nat iptable_nat ip_tables ip6_tables xt_conntrack xt_MASQUERADE xt_addrtype \
	veth bridge af_packet dummy macvlan ipvlan vxlan tun fuse zram; do
	modprobe -q $m || :
done
ip link set lo up
ip addr add 192.168.127.2/24 dev eth0
ip link set eth0 up
ip route add default via 192.168.127.1
echo nameserver 192.168.127.1 > /etc/resolv.conf
echo 127.0.0.1 localhost tugg > /etc/hosts
hostname tugg
echo 1 > /proc/sys/net/ipv4/ip_forward

# Swap space in the memory itself, compressed. A step for which the memory is too little gets slower
# first, and is not ended at once.
if [ -e /sys/block/zram0/disksize ]; then
	echo $(($(sed -n 's/^MemTotal: *\([0-9]*\) kB$/\1/p' /proc/meminfo) / 2))K > /sys/block/zram0/disksize
	mkswap /dev/zram0 > /dev/null
	swapon /dev/zram0
fi

# Docker itself gets no more memory for the files that it unpacks than it needs.
echo +memory > /sys/fs/cgroup/cgroup.subtree_control
mkdir -p /sys/fs/cgroup/tugg
echo 512M > /sys/fs/cgroup/tugg/memory.high
