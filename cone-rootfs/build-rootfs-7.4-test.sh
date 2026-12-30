#!/bin/sh
set -eu

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
KOUT="/home/kuku/Projects/techo5-aether-cone/kernel-7.4/out"
KFW="/home/kuku/Projects/techo5-aether-cone/kernel-7.4/board/firmware/mrvl/sd8797_uapsta.bin"
OUT_IMG="$SCRIPT_DIR/rootfs-cone-7.4-test.img"

[ -f "$KOUT/zImage" ] || { echo "Missing $KOUT/zImage"; exit 1; }
[ -f "$KOUT/imx6sl-aether-cone.dtb" ] || { echo "Missing $KOUT/imx6sl-aether-cone.dtb"; exit 1; }
[ -d "$KOUT/modules/lib/modules/7.4.0" ] || { echo "Missing $KOUT/modules/lib/modules/7.4.0"; exit 1; }
[ -f "$KFW" ] || { echo "Missing $KFW"; exit 1; }
[ -d "$SCRIPT_DIR/stage" ] || { echo "Missing $SCRIPT_DIR/stage"; exit 1; }

docker run --rm --privileged \
  -v "$SCRIPT_DIR:/work" \
  -v "$KOUT:/kout:ro" \
  -v "$KFW:/kfw/sd8797_uapsta.bin:ro" \
  alpine:3.21 sh -c '
    set -eu
    apk add --no-cache e2fsprogs >/dev/null

    S=/work/stage-7.4
    rm -rf "$S"
    cp -a /work/stage "$S"

    # Replace kernel, DTB, modules, and Marvell firmware for Linux 7.4
    rm -rf "$S/boot" "$S/lib/modules"
    mkdir -p "$S/boot" "$S/lib/modules" "$S/lib/firmware/mrvl"
    cp /kout/zImage "$S/boot/zImage"
    cp /kout/imx6sl-aether-cone.dtb "$S/boot/morse.tiburon.dvt.dtb"
    cp -a /kout/modules/lib/modules/7.4.0 "$S/lib/modules/7.4.0"
    rm -f "$S/lib/modules/7.4.0/build" "$S/lib/modules/7.4.0/source"
    cp /kfw/sd8797_uapsta.bin "$S/lib/firmware/mrvl/sd8797_uapsta.bin"

    # Install latest cone-mcud v2.0.2-go and A/B Wi-Fi fallback watchdog
    cp /work/cone-assets/cone-mcud "$S/usr/bin/cone-mcud"
    chmod 0755 "$S/usr/bin/cone-mcud"
    mkdir -p "$S/usr/local/sbin"
    cp /work/cone-wifi-fallback.sh "$S/usr/local/sbin/cone-wifi-fallback.sh"
    chmod 0755 "$S/usr/local/sbin/cone-wifi-fallback.sh"

    # Mark as A/B test partition (enables -no-confirm + Wi-Fi fallback watchdog)
    touch "$S/etc/cone-test-partition"

    # rcS tailored for Linux 7.4 Phase 1 (boot + Wi-Fi + SSH + cone-mcud + fallback)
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
mkdir -p /run/dbus /run/wpa_supplicant /tmp/var/log /tmp/var/run/dbus

hostname -F /etc/hostname
ip link set lo up

# Persistent /var (mcache) and /var/etc (metc) with safe fallbacks
e2fsck -p /dev/mmcblk0p6 >/dev/null 2>&1 || true
mount -t ext4 -o rw,noatime /dev/mmcblk0p6 /var || true
LOG_DIR=/tmp
PERSIST_LOG=/tmp/kernel-7.4-boot.log
if mountpoint -q /var; then
  mkdir -p /var/etc /var/log /var/techo5/state /var/techo5/addons /var/techo5/usr/share/techo5
  [ -d /var/run/dbus ] || mkdir -p /var/run/dbus
  LOG_DIR=/var/log
  PERSIST_LOG=/var/kernel-7.4-boot.log
  e2fsck -p /dev/mmcblk0p5 >/dev/null 2>&1 || true
  mount -t ext4 -o rw,noatime /dev/mmcblk0p5 /var/etc || true
fi

{
  echo "=== Linux 7.4 boot test $(uname -a) ==="
  cat /proc/cmdline
} > "$PERSIST_LOG" 2>&1 || true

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

# Load mainline Marvell 88W8797 Wi-Fi and TAS5731 speaker drivers
modprobe mwifiex_sdio >>"$PERSIST_LOG" 2>&1 || true
modprobe snd-soc-tas57xx >>"$PERSIST_LOG" 2>&1 || true
modprobe snd-soc-imx-tas57xx >>"$PERSIST_LOG" 2>&1 || true

# Wait for mlan0 or wlan0
WIFI_IFACE=""
i=0
while [ -z "$WIFI_IFACE" ] && [ $i -lt 40 ]; do
  if [ -d /sys/class/net/mlan0 ]; then
    WIFI_IFACE=mlan0
  elif [ -d /sys/class/net/wlan0 ]; then
    WIFI_IFACE=wlan0
  else
    sleep 0.5
    i=$((i + 1))
  fi
done
echo "WIFI_IFACE=${WIFI_IFACE:-NONE}" >>"$PERSIST_LOG" 2>&1 || true
lsmod >>"$PERSIST_LOG" 2>&1 || true

if [ -n "$WIFI_IFACE" ]; then
  ip link set "$WIFI_IFACE" up 2>>"$PERSIST_LOG" || true
  wpa_supplicant -B -Dnl80211 -i "$WIFI_IFACE" -c /etc/wpa_supplicant/wpa_supplicant.conf -P /run/wpa_supplicant.pid >>"$PERSIST_LOG" 2>&1 || true
  udhcpc -i "$WIFI_IFACE" -b -p /run/udhcpc.pid -s /usr/share/udhcpc/default.script -x hostname:aether-cone >>"$PERSIST_LOG" 2>&1 || true
fi

# Start Dropbear key-only SSH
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

# Start cone-mcud v2.0.2-go (uses -no-confirm only on A/B test partitions)
CONE_MCUD_ARGS=""
if [ -f /etc/cone-test-partition ]; then
  CONE_MCUD_ARGS="-no-confirm"
fi
(while true; do
  DBUS_SYSTEM_BUS_ADDRESS=unix:path=/var/run/dbus/system_bus_socket /usr/bin/cone-mcud $CONE_MCUD_ARGS
  sleep 2
done) >"$LOG_DIR/cone-mcud.log" 2>&1 &

# Clear boot LED ring animation once cone-mcud is up
(sleep 3 && DBUS_SYSTEM_BUS_ADDRESS=unix:path=/var/run/dbus/system_bus_socket \
  dbus-send --system --print-reply --dest=com.morseproject.tunehardwared \
    /com/morseproject/tunehardwared com.morseproject.tunehardwared.ResetLeds >/dev/null 2>&1 || true) &

# A/B Wi-Fi fallback watchdog (only when marked as test partition)
if [ -f /etc/cone-test-partition ] && [ -x /usr/local/sbin/cone-wifi-fallback.sh ]; then
  IFACE="${WIFI_IFACE:-mlan0}" TIMEOUT=90 FALLBACK_PART=A \
    /usr/local/sbin/cone-wifi-fallback.sh >>"$PERSIST_LOG" 2>&1 &
fi

# Set safe TAS5731 mixer defaults (auto-detect card by name)
AMP_CARD="$(awk '/tas57xx/ {print $1; exit}' /proc/asound/cards 2>/dev/null || true)"
if [ -n "$AMP_CARD" ]; then
  amixer -c "$AMP_CARD" sset Master 207 >/dev/null 2>&1 || true
  amixer -c "$AMP_CARD" sset Speaker 185 unmute >/dev/null 2>&1 || true
  amixer -c "$AMP_CARD" sset "2.1 Mode" on >/dev/null 2>&1 || true
fi

# Configure CS53L30 for digital microphones (DMIC1/DMIC2, +11dB matching stock DTS)
MIC_CARD="$(awk '/conemic|cone-mic|cs53l30/ {print $1; exit}' /proc/asound/cards 2>/dev/null || true)"
if [ -n "$MIC_CARD" ]; then
  amixer -c "$MIC_CARD" sset "Input Mux 1" "DMIC1_SEL" >/dev/null 2>&1 || true
  amixer -c "$MIC_CARD" sset "Input Mux 2" "DMIC2_SEL" >/dev/null 2>&1 || true
  amixer -c "$MIC_CARD" sset "Input 1 Channel Select" "DMIC1 On AB In" >/dev/null 2>&1 || true
  amixer -c "$MIC_CARD" sset "Input 2 Channel Select" "DMIC2 On AB In" >/dev/null 2>&1 || true
  for ch in "ADC1A Digital" "ADC1B Digital" "ADC2A Digital" "ADC2B Digital"; do
    amixer -c "$MIC_CARD" sset "$ch" 11dB >/dev/null 2>&1 || true
  done
  for ch in "ADC1A Digital Boost" "ADC1B Digital Boost" "ADC2A Digital Boost" "ADC2B Digital Boost"; do
    amixer -c "$MIC_CARD" sset "$ch" 1 >/dev/null 2>&1 || true
  done
fi

# NTP sync in background
(sleep 10 && ntpd -n -q -p pool.ntp.org >/dev/null 2>&1 || true) &

# Start TECHO5 echod in respawn loop
(while true; do
  /usr/local/bin/echod-arm-cone run
  sleep 3
done) >"$LOG_DIR/echod.log" 2>&1 &

echo "TECHO5 Aether Cone Linux 7.4 boot complete."
RCS
    chmod 0755 "$S/etc/init.d/rcS"

    # Pack ext4 image matching U-Boot 2013.06 requirements
    rm -f /work/rootfs-cone-7.4-test.img
    dd if=/dev/zero of=/work/rootfs-cone-7.4-test.img bs=1M count=250 status=none
    mkfs.ext4 -F -b 1024 -I 128 -L techo5-cone-74 \
      -O ^metadata_csum,^64bit,^orphan_file,^metadata_csum_seed \
      -d "$S" /work/rootfs-cone-7.4-test.img
    e2fsck -fy /work/rootfs-cone-7.4-test.img
    du -sh "$S/boot" "$S/lib/modules" "$S/lib/firmware"
  '

ls -lh "$OUT_IMG"
echo "Done: $OUT_IMG"
