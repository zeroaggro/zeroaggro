# A throwaway "VM" for the relay self-update drill (relay-drill.sh): systemd
# as PID 1 on Debian. Never published.
FROM debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends systemd systemd-sysv ca-certificates curl \
 && rm -rf /var/lib/apt/lists/* \
 && systemctl mask getty@tty1.service console-getty.service systemd-firstboot.service \
      systemd-udevd.service systemd-udevd-control.socket systemd-udevd-kernel.socket
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
