#!/bin/bash
set -euo pipefail

BASE_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_DIR="$(cd "$BASE_DIR/.." && pwd)"
OUT_IMG="$BASE_DIR/rootfs-cone.img"
ECHOD_BIN="$REPO_DIR/echod/bin/echod-arm-cone"
CONE_HOST="${CONE_HOST:-192.168.1.183}"

echo "[1/3] Fetching wpa_supplicant.conf from active ConnMan profile (no secret printed)..."
mkdir -p "$BASE_DIR/overlay"
ssh -o BatchMode=yes -o StrictHostKeyChecking=no \
    -o HostKeyAlgorithms=+ssh-rsa -o PubkeyAcceptedKeyTypes=+ssh-rsa \
    "root@${CONE_HOST}" '
  set -e
  f="/var/etc/connman/wifi_6cadf8024b33_434241202d20576f7a206f62736572776163796a6e79_managed_psk/settings"
  ssid=$(grep "^Name=" "$f" | cut -d= -f2-)
  psk=$(grep "^Passphrase=" "$f" | cut -d= -f2-)
  printf "ctrl_interface=/run/wpa_supplicant\nupdate_config=0\n\nnetwork={\n    ssid=\"%s\"\n    psk=\"%s\"\n    key_mgmt=WPA-PSK\n}\n" "$ssid" "$psk"
' > "$BASE_DIR/overlay/wpa_supplicant.conf"
chmod 0600 "$BASE_DIR/overlay/wpa_supplicant.conf"

echo "[2/3] Building Alpine 3.21 (armv7) rootfs inside Docker (preserving root:root ownership)..."
docker run --rm --privileged --platform linux/arm/v7 \
  -v "$BASE_DIR:/work" \
  -v "$ECHOD_BIN:/echod-arm-cone:ro" \
  alpine:3.21 sh -c '
    set -e
    apk add --no-cache \
      busybox dbus glib dropbear wpa_supplicant wireless-tools \
      alsa-utils ca-certificates tzdata e2fsprogs kmod util-linux iproute2 >/dev/null
    rm -rf /var/cache/apk/*

    rm -rf /work/stage
    mkdir -p /work/stage
    cp -a /bin /sbin /lib /usr /etc /var /root /work/stage/
    S=/work/stage
    mkdir -p "$S/boot" "$S/dev" "$S/proc" "$S/sys" "$S/tmp" "$S/run" "$S/mnt" "$S/data/misc"

    # Static early-boot device nodes (safe fallback if CONFIG_DEVTMPFS_MOUNT is delayed)
    mknod -m 600 "$S/dev/console" c 5 1
    mknod -m 666 "$S/dev/null" c 1 3
    mknod -m 666 "$S/dev/zero" c 1 5

    # Kernel, DTB, modules, Wi-Fi firmware (owned by 0:0)
    cp -a /work/cone-assets/boot/. "$S/boot/"
    cp -a /work/cone-assets/lib/modules "$S/lib/"
    cp -a /work/cone-assets/lib/firmware "$S/lib/"
    chown -R 0:0 "$S/boot" "$S/lib/modules" "$S/lib/firmware"

    mkdir -p "$S/etc/modprobe.d"
    cat > "$S/etc/modprobe.d/mlan.conf" <<EOF
alias sd8??? sd8xxx
options sd8xxx drv_mode=3 cfg80211_wext=5 drvdbg=0
EOF

    # cone-mcud (Go static ARMv7, no statx_shim needed) + fallback watchdog + D-Bus policy + echod-arm-cone
    install -D -m 0755 /work/cone-assets/cone-mcud "$S/usr/bin/cone-mcud"
    install -D -m 0755 /work/cone-wifi-fallback.sh "$S/usr/local/sbin/cone-wifi-fallback.sh"
    install -D -m 0644 /work/cone-assets/com.morseproject.tunehardwared.conf \
      "$S/etc/dbus-1/system.d/com.morseproject.tunehardwared.conf"
    install -D -m 0755 /echod-arm-cone "$S/usr/local/bin/echod-arm-cone"

    # Persistent symlinks onto /var (mmcblk0p6)
    ln -sfn /var/techo5/state "$S/data/misc/echolocal"
    ln -sfn /var/techo5/addons "$S/data/techo5-addons"
    ln -sfn /var/techo5/usr/share/techo5 "$S/usr/share/techo5"

    # SSH authorized_keys + persistent host key symlink (/ is ro)
    install -d -m 0700 "$S/root/.ssh" "$S/etc/dropbear"
    install -m 0600 /work/cone-assets/authorized_keys "$S/root/.ssh/authorized_keys"
    ln -sfn /var/etc/ssh/dropbear_ed25519_host_key "$S/etc/dropbear/dropbear_ed25519_host_key"

    # Pre-generate /etc/machine-id & /var/run -> /run (/ is ro)
    cat /proc/sys/kernel/random/uuid | tr -d "-" > "$S/etc/machine-id"
    rm -rf "$S/var/run"
    ln -sfn /run "$S/var/run"

    # Wi-Fi config (update_config=0 on read-only /)
    install -d -m 0700 "$S/etc/wpa_supplicant"
    install -m 0600 /work/overlay/wpa_supplicant.conf "$S/etc/wpa_supplicant/wpa_supplicant.conf"

    # Hostname / hosts / fstab / inittab / resolv.conf
    echo "aether-cone" > "$S/etc/hostname"
    cat > "$S/etc/hosts" <<EOF
127.0.0.1	localhost aether-cone
::1		localhost aether-cone
EOF

    cat > "$S/etc/fstab" <<EOF
/dev/root		/		ext4	ro,noatime	0 1
LABEL=mcache		/var		ext4	rw,noatime	0 2
LABEL=metc		/var/etc	ext4	rw,noatime	0 2
proc			/proc		proc	defaults	0 0
sysfs			/sys		sysfs	defaults	0 0
devtmpfs		/dev		devtmpfs	defaults	0 0
devpts			/dev/pts	devpts	gid=5,mode=620	0 0
tmpfs			/dev/shm	tmpfs	mode=1777	0 0
tmpfs			/tmp		tmpfs	size=25%	0 0
tmpfs			/run		tmpfs	mode=0755	0 0
EOF

    cat > "$S/etc/inittab" <<EOF
::sysinit:/etc/init.d/rcS
ttymxc1::respawn:/sbin/getty -L ttymxc1 115200 vt100
::ctrlaltdel:/sbin/reboot
::shutdown:/bin/umount -a -r
EOF

    mkdir -p "$S/etc/init.d" "$S/usr/share/udhcpc"
    cat > "$S/usr/share/udhcpc/default.script" <<'\''UDHCPC'\''
#!/bin/sh
case "$1" in
  deconfig)
    ip addr flush dev "$interface"
    ip link set "$interface" up
    ;;
  bound|renew)
    ip addr flush dev "$interface"
    ip addr add "$ip/${mask:-24}" dev "$interface"
    if [ -n "$router" ]; then
      ip route del default 2>/dev/null || true
      for r in $router; do
        ip route add default via "$r" dev "$interface"
        break
      done
    fi
    if [ -n "$dns" ]; then
      : > /tmp/resolv.conf
      for d in $dns; do
        echo "nameserver $d" >> /tmp/resolv.conf
      done
    fi
    ;;
esac
UDHCPC
    chmod 0755 "$S/usr/share/udhcpc/default.script"
    ln -sfn /tmp/resolv.conf "$S/etc/resolv.conf"

    cat > "$S/etc/init.d/rcS" <<'\''RCS'\''
#!/bin/sh
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

mount -t proc proc /proc
mount -t sysfs sysfs /sys
mountpoint -q /dev || mount -t devtmpfs devtmpfs /dev
mkdir -p /dev/pts /dev/shm /tmp /run
mount -t devpts devpts /dev/pts -o gid=5,mode=620
mount -t tmpfs tmpfs /dev/shm -o mode=1777
mount -t tmpfs tmpfs /tmp -o size=25%,mode=1777
mount -t tmpfs tmpfs /run -o mode=0755
# Create /run and /tmp/var subdirectories AFTER tmpfs is mounted!
mkdir -p /run/dbus /run/wpa_supplicant /tmp/var/log /tmp/var/run/dbus

hostname -F /etc/hostname
ip link set lo up

# Persistent /var (mcache) and /var/etc (metc) with safe fallbacks
e2fsck -p /dev/mmcblk0p6 >/dev/null 2>&1 || true
mount -t ext4 -o rw,noatime /dev/mmcblk0p6 /var || true
LOG_DIR=/tmp
if mountpoint -q /var; then
  mkdir -p /var/etc /var/log /var/techo5/state /var/techo5/addons /var/techo5/usr/share/techo5
  [ -d /var/run/dbus ] || mkdir -p /var/run/dbus
  LOG_DIR=/var/log
  e2fsck -p /dev/mmcblk0p5 >/dev/null 2>&1 || true
  mount -t ext4 -o rw,noatime /dev/mmcblk0p5 /var/etc || true
fi

# Modern key-only SSH (Dropbear) with explicit -r key and writable /tmp fallback
SSH_KEY_DIR=/var/etc/ssh
if ! mountpoint -q /var/etc 2>/dev/null; then
  SSH_KEY_DIR=/tmp/ssh
fi
mkdir -p "$SSH_KEY_DIR" 2>/dev/null || { SSH_KEY_DIR=/tmp/ssh; mkdir -p "$SSH_KEY_DIR"; }
HOST_KEY="$SSH_KEY_DIR/dropbear_ed25519_host_key"
if [ ! -s "$HOST_KEY" ]; then
  dropbearkey -t ed25519 -f "$HOST_KEY" || {
    HOST_KEY=/tmp/dropbear_ed25519_host_key
    dropbearkey -t ed25519 -f "$HOST_KEY"
  }
fi

# Load Marvell 88W8797 Wi-Fi + PMIC modules
modprobe compat 2>/dev/null || true
modprobe cfg80211 2>/dev/null || true
modprobe mlan 2>/dev/null || true
modprobe sd8xxx drv_mode=3 cfg80211_wext=5 drvdbg=0 2>/dev/null || true
modprobe pm_mgr 2>/dev/null || true

# Wait for mlan0
i=0
while [ ! -d /sys/class/net/mlan0 ] && [ $i -lt 30 ]; do
  sleep 0.5
  i=$((i + 1))
done

# Bring up Wi-Fi and DHCP
ip link set mlan0 up 2>/dev/null || true
wpa_supplicant -B -Dnl80211 -i mlan0 -c /etc/wpa_supplicant/wpa_supplicant.conf -P /run/wpa_supplicant.pid
udhcpc -i mlan0 -b -p /run/udhcpc.pid -s /usr/share/udhcpc/default.script -x hostname:aether-cone

# Start Dropbear key-only SSH (explicit -r, no -R on ro /)
dropbear -s -p 22 -r "$HOST_KEY" -P /run/dropbear.pid

# System D-Bus
dbus-daemon --system
i=0
while [ ! -S /var/run/dbus/system_bus_socket ] && [ $i -lt 25 ]; do
  sleep 0.2
  i=$((i + 1))
done
if [ -S /var/run/dbus/system_bus_socket ] && [ ! -e /run/dbus/system_bus_socket ]; then
  ln -sfn /var/run/dbus/system_bus_socket /run/dbus/system_bus_socket
fi

# Start cone-mcud (Go v2.0.1-go; supports -no-confirm for A/B test partitions)
CONE_MCUD_ARGS=""
if [ -f /etc/cone-test-partition ]; then
  CONE_MCUD_ARGS="-no-confirm"
fi
(while true; do
  DBUS_SYSTEM_BUS_ADDRESS=unix:path=/var/run/dbus/system_bus_socket /usr/bin/cone-mcud $CONE_MCUD_ARGS
  sleep 2
done) >"$LOG_DIR/cone-mcud.log" 2>&1 &

if [ -f /etc/cone-test-partition ] && [ -x /usr/local/sbin/cone-wifi-fallback.sh ]; then
  /usr/local/sbin/cone-wifi-fallback.sh >"$LOG_DIR/cone-wifi-fallback.log" 2>&1 &
fi

# Set TAS5731 Master to 0.00 dB unity gain for echod software volume
amixer -c 0 sset Master 207 >/dev/null 2>&1 || true

# NTP sync in background
(sleep 10 && ntpd -n -q -p pool.ntp.org >/dev/null 2>&1 || true) &

# Start TECHO5 echod in respawn loop
(while true; do
  /usr/local/bin/echod-arm-cone run
  sleep 3
done) >"$LOG_DIR/echod.log" 2>&1 &

echo "TECHO5 Aether Cone Alpine rootfs boot complete."
RCS
    chmod 0755 "$S/etc/init.d/rcS"

    # Match stock mmcblk0p3 ext4 parameters exactly (b=1024, I=128, no orphan_file/metadata_csum/64bit)
    rm -f /work/rootfs-cone.img
    dd if=/dev/zero of=/work/rootfs-cone.img bs=1M count=250 status=none
    mkfs.ext4 -F -b 1024 -I 128 -L techo5-cone \
      -O ^metadata_csum,^64bit,^orphan_file,^metadata_csum_seed \
      -d "$S" /work/rootfs-cone.img
    e2fsck -fy /work/rootfs-cone.img
    dumpe2fs -h /work/rootfs-cone.img 2>/dev/null | grep -E "Block size|Inode size|Filesystem features|Block count|Inode count"
  '

ls -lh "$OUT_IMG"
echo "Done: $OUT_IMG"
