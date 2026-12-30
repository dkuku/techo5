#!/bin/sh
# A/B Wi-Fi boot fallback watchdog for Aether Cone test partitions.
# Pair with: /usr/bin/cone-mcud -no-confirm
#
# Waits up to TIMEOUT monotonic seconds for IFACE to obtain a non-link-local
# IPv4 address and default gateway (optionally verified via ICMP ping).
# On success: calls SetBootConfig(current, 0) and verifies via GetBootConfig.
# On failure: calls SetBootConfig(fallback, 0), verifies via GetBootConfig,
# waits 1s for MCU commit, then runs sync && reboot.

set -u

IFACE="${IFACE:-mlan0}"
TIMEOUT="${TIMEOUT:-90}"
FALLBACK_PART="${FALLBACK_PART:-A}"
SKIP_PING="${SKIP_PING:-0}"
DBUS_ADDR="${DBUS_SYSTEM_BUS_ADDRESS:-unix:path=/var/run/dbus/system_bus_socket}"
DRY_RUN=0

for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=1 ;;
  esac
done

case "$TIMEOUT" in
  ''|*[!0-9]*|0)
    echo "cone-wifi-fallback: invalid TIMEOUT='$TIMEOUT' (want positive integer)"
    exit 1
    ;;
esac

part_to_byte() {
  case "$1" in
    a|A) echo 65 ;;
    b|B) echo 66 ;;
    f|F) echo 70 ;;
    *) echo "" ;;
  esac
}

uptime_sec() {
  cut -d. -f1 /proc/uptime 2>/dev/null || echo 0
}

dbus_call() {
  DBUS_SYSTEM_BUS_ADDRESS="$DBUS_ADDR" \
    dbus-send --system --print-reply --reply-timeout=5000 \
      --dest=com.morseproject.tunehardwared \
      /com/morseproject/tunehardwared \
      "$@"
}

# Sets boot config via D-Bus and verifies with GetBootConfig (retried).
set_and_verify_boot_config() {
  want_byte="$1"
  max_tries="${2:-10}"
  if [ "$DRY_RUN" -eq 1 ]; then
    echo "cone-wifi-fallback: [dry-run] SetBootConfig($want_byte, 0) + verify GetBootConfig"
    return 0
  fi

  try=1
  while [ "$try" -le "$max_tries" ]; do
    if dbus_call com.morseproject.tunehardwared.SetBootConfig "uint32:$want_byte" uint32:0 >/dev/null 2>&1; then
      sleep 1
      reply="$(dbus_call com.morseproject.tunehardwared.GetBootConfig 2>/dev/null || true)"
      got_byte="$(echo "$reply" | awk '/uint32/ {print $2; exit}')"
      if [ "$got_byte" = "$want_byte" ]; then
        echo "cone-wifi-fallback: verified BootType=$got_byte (try $try/$max_tries)"
        return 0
      fi
      echo "cone-wifi-fallback: verify mismatch got='$got_byte' want='$want_byte' (try $try/$max_tries)"
    else
      echo "cone-wifi-fallback: SetBootConfig($want_byte, 0) failed (try $try/$max_tries)"
    fi
    sleep 2
    try=$((try + 1))
  done
  return 1
}

# Read exact partition= token from /proc/cmdline without globbing.
CUR_PART=""
set -f
for tok in $(cat /proc/cmdline 2>/dev/null); do
  case "$tok" in
    partition=?)
      CUR_PART="${tok#partition=}"
      break
      ;;
  esac
done
set +f

CUR_BYTE="$(part_to_byte "$CUR_PART")"
FB_BYTE="$(part_to_byte "$FALLBACK_PART")"

if [ -z "$CUR_BYTE" ] || [ -z "$FB_BYTE" ]; then
  echo "cone-wifi-fallback: invalid partition (current='$CUR_PART', fallback='$FALLBACK_PART'), aborting"
  exit 1
fi

# Never auto-rollback if we are already on the fallback partition.
if [ "$CUR_BYTE" -eq "$FB_BYTE" ]; then
  echo "cone-wifi-fallback: already on fallback partition '$FALLBACK_PART', nothing to do"
  exit 0
fi

echo "cone-wifi-fallback: monitoring $IFACE for up to ${TIMEOUT}s monotonic (current=$CUR_PART, fallback=$FALLBACK_PART)"

start_s="$(uptime_sec)"
while true; do
  ip_addr="$(ip -4 addr show "$IFACE" 2>/dev/null | awk '/inet / {sub(/\/.*/, "", $2); print $2; exit}')"
  case "$ip_addr" in
    ""|169.254.*)
      ;;
    *)
      gw="$(ip route show default dev "$IFACE" 2>/dev/null | awk '$1=="default" && $2=="via" {print $3; exit}')"
      if [ -n "$gw" ]; then
        if [ "$SKIP_PING" -eq 1 ]; then
          echo "cone-wifi-fallback: network OK (ip=$ip_addr gw=$gw ping=skipped), confirming '$CUR_PART'"
          set_and_verify_boot_config "$CUR_BYTE" 10
          exit $?
        elif ping -c 1 -W 2 -w 2 "$gw" >/dev/null 2>&1; then
          echo "cone-wifi-fallback: network OK (ip=$ip_addr gw=$gw), confirming '$CUR_PART'"
          set_and_verify_boot_config "$CUR_BYTE" 10
          exit $?
        fi
      fi
      ;;
  esac

  now_s="$(uptime_sec)"
  if [ $((now_s - start_s)) -ge "$TIMEOUT" ]; then
    break
  fi
  sleep 2
done

echo "cone-wifi-fallback: network FAILED after ${TIMEOUT}s, rolling back to '$FALLBACK_PART'"
if set_and_verify_boot_config "$FB_BYTE" 15; then
  if [ "$DRY_RUN" -eq 0 ]; then
    sync
    reboot
  fi
else
  echo "cone-wifi-fallback: ERROR failed to set/verify rollback to '$FALLBACK_PART'"
  exit 1
fi
