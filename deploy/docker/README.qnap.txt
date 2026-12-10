QNAP Container Station deployment

Build the existing no-dhcp image for the NAS architecture, plus the observer:
  tools/build_docker.sh --platform linux/amd64 --variant no-dhcp --tag VERSION
  docker buildx build --platform linux/amd64 -f deploy/docker/Dockerfile.monitor -t go-ac-monitor:VERSION --load .
Transfer/load both images on the NAS. No registry publication is required.

Use compose.qnap.yml as /share/Container/uacgo/app/compose.yaml.
Create an adjacent .env with:
  AC_IMAGE=go-ac:VERSION-amd64
  AC_MONITOR_IMAGE=go-ac-monitor:VERSION
  AC_ROOT=/share/Container/uacgo
  AC_CONTROL_IP=192.0.2.5
  AC_INTERFACE=qvs0
  AC_TIMEZONE=Asia/Singapore
  AC_HTTP_PORT=18090
  AC_UID=1000
  AC_GID=100
Replace the documentation address, interface and numeric user/group with the
NAS values. Host networking reuses the NAS address; confirm UDP5246 and the
chosen HTTP port are free. No NAS bridge/VLAN changes are necessary.

Persistent layout, owned by that numeric user/group:
  app/compose.yaml and app/.env   Container Station Compose project
  data/                          controller configuration, DB and history
  certs/cacert.pem, privkey.pem   original AP DTLS credentials, mounted read-only
  logs/                          controller.jsonl, optional debug wire.jsonl
  monitor/                       read-only observer status and rolling journal
  expected-aps.json               expected AP MAC/name/address list
  archives/                      optional private migration/diagnostic backups
Use private file permissions. Keep wireless credentials, keys, raw logs and
.env outside Git and outside the image. The container user must be able to
read its certificates and write data/logs/monitor through the bind mounts.

When migrating, stop the source AC before taking the final consistent copy of
data. Keep the original binary, configuration, certificates and logs for
rollback. Adjust only the saved local interface name to the NAS interface;
preserve wireless configuration and identity. Disable the source AC's autostart
before starting the target, so a source reboot cannot create a second AC.

QNAP's bundled Compose binary can be located below its package directory:
  /sbin/getcfg container-station Install_Path -f /etc/config/qpkg.conf
  PACKAGE/usr/local/lib/docker/cli-plugins/docker-compose
An explicit DOCKER_CONFIG owned by the deployment user avoids inaccessible
per-user settings in the QNAP wrapper's default home directory.

Compose create prepares stopped containers and standard project labels.
Compose up -d starts the project; Container Station discovers it as uacgo in
the Applications list, including its AC and read-only observer services.
Verify this in Container Station, not just with docker ps. The UI reads the
project's Compose configuration from the recorded working directory.

Both services restart unless explicitly stopped. Both run without Linux
capabilities, with read-only roots and writable persistent bind mounts. The
AC uses the no-DHCP profile. The observer waits for the HTTP health check and
only polls the management API and reads events; it does not act as an AC.

The NAS profile defaults to normal logging, 32 MiB per segment and 8 backups
per event/trace stream; these NAS-specific budgets can be changed in .env.
The raw trace writes only while debug logging is enabled. Runtime switching
is available in Program settings -> Logging and does not require a restart.
Container stdout remains visible in Container Station with bounded Docker
log rotation. Do not remove bind directories when recreating containers.

After starting, verify both APs return to RUN, telemetry continues, event log
errors/drops remain zero, and config differs only in local interface metadata.
Check data/log bind mounts and retained controller run IDs across a recreate.
Rollback requires stopping the NAS AC first, then re-enabling the source.
