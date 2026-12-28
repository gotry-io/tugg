# Mounts the disk for Docker's data. It is made with the first start, when it is beyond repair, and when
# Docker does not start with it ("new"): it holds nothing that cannot be made again.
data=$1
used=$data/in-use # from here until Docker has ended and everything is written ("done")
make() { mke2fs -q -F -t ext4 -m 0 -E lazy_itable_init=1,lazy_journal_init=1,nodiscard /dev/vdb; }
try() { mkdir -p "$data" && mount -o noatime,noinit_itable /dev/vdb "$data" 2>/dev/null; }
case $2 in
done)
	sync && rm "$used"
	exit
	;;
new) umount "$data" && make && try || exit ;;
*)
	blkid /dev/vdb > /dev/null || make
	try || { e2fsck -f -y /dev/vdb; try; } || { make && try; } || exit
	;;
esac
# Docker does not wait until the files of an image are on the disk. When the machine was cut off, some can be
# empty, and Docker would not notice. Volumes stay: they have the records, which are written before they
# count, and the files of the projects, which are checked with each use.
if [ -e "$used" ]; then
	find "$data" -mindepth 1 -maxdepth 1 ! -name volumes ! -name in-use -exec rm -rf {} + || exit
fi
: > "$used" && sync
