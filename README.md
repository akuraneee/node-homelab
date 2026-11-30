# NODE

NODE is a self-hosted Linux administration console for host metrics, Docker, registered scripts, and interactive SSH. It runs as a Go binary with embedded Svelte assets and SQLite persistence. It is intended for administrators of the host and the configured services.

## Quick start

Add this service and volume to your Compose file and set the build path to your NODE checkout. Replace the password expression with your own quoted private passphrase of at least 12 bytes, or set the variable in your Compose environment. Anyone with access to the container configuration can read an inline password.

```yaml
services:
  node:
    build: /path/to/node-homelab
    restart: unless-stopped
    ports:
      - "127.0.0.1:8080:8080"
    environment:
      NODE_LISTEN: "0.0.0.0:8080"
      NODE_ADMIN_PASSWORD: ${NODE_ADMIN_PASSWORD:?Set a private administrator password of at least 12 bytes}
    volumes:
      - data:/data

volumes:
  data:
```

Run `docker compose up -d --build node`, open `http://127.0.0.1:8080`, and sign in as `admin`. The named volume retains dashboard data. With an environment password, restarting the service requires signing in again. From a local checkout, the supplied Compose file builds from the current directory.

The single service runs the dashboard and database. For live host metrics, Docker inventory, actions, or terminal targets, use the advanced deployment below. Existing installations using a mounted config and password hash should select the advanced Compose file to retain their configuration.

## Advanced deployment

From the repository checkout, select the full Compose stack for the commands below.

```sh
export COMPOSE_FILE=compose.advanced.yml
```

Use a Linux host with Docker Engine API 1.44 or later and Docker Compose v2. The origin defaults to `http://127.0.0.1:8080`, which works on the server itself or over an SSH port forward. For Android or other network clients, configure an HTTPS origin.

```sh
cp config.example.yaml config.yaml
cp .env.example .env
mkdir -p secrets
stat -Lc '%g' /var/run/docker.sock
docker compose build node
```

Set `DOCKER_GID` in `.env` to the number printed by `stat`. Set `DOCKER_SOCKET` if using a different daemon socket. Create the local credential hash. In Bash, the following reads the password without echoing it or putting it in the shell command line.

```bash
read -rs -p 'NODE administrator password: ' NODE_PASSWORD
printf '\n'
(umask 077; printf '%s\n' "$NODE_PASSWORD" |
  docker run --rm -i node-homelab:local hash-password > secrets/node_password)
unset NODE_PASSWORD
sudo chown 11080:11080 secrets secrets/node_password
sudo chmod 0700 secrets
sudo chmod 0400 secrets/node_password
docker compose up -d --build
docker compose ps
wget -qO- http://127.0.0.1:8080/healthz
```

The health endpoint returns `{"status":"ok"}`. From another computer with SSH access to the server, forward the console port and open `http://127.0.0.1:8080` on that computer.

```sh
ssh -N -L 8080:127.0.0.1:8080 your-user@your-server
```

Use a password of at least 12 bytes. Keep `config.yaml` readable by container UID 11080. If using rootless Docker or user namespace remapping, map the container UID and Docker socket GID into the corresponding host IDs. Sign in as the configured user, `admin` by default. For a basic LAN setup without a tunnel, keep the published port on loopback and terminate TLS in a reverse proxy configured for your HTTPS origin. Forward SSE without buffering and allow WebSocket upgrades.

The advanced Compose file starts the web console and Docker bridge. Enable host metrics by installing the native collector and adding the collector overlay below. The dashboard displays unavailable values until the collector connects. Docker inventories and logs work without the collector.

### Docker inventory and controls

NODE discovers containers automatically, including Compose project labels. Apply the label to services you want to manage and recreate the corresponding containers with Compose.

```yaml
services:
  example:
    labels:
      node.manage: "true"
```

`docker_writes: false` disables lifecycle changes for all containers. The bridge also excludes services marked `node.internal=true`. Docker logs depend on the configured logging driver. Container network numbers are cumulative received and transmitted bytes. Inspection exposes a limited set of fields and omits environment variables.

## Alpine Linux host services

The collector runs directly on Linux so it sees the host’s real processes, network namespace, mounted filesystems, kernel metadata, hwmon sensors and software RAID. It publishes a read-only snapshot over a Unix socket. The runner is a separate service and account. Neither service uses systemd.

Build the Linux binary on the target architecture or extract it from the built image.

```sh
node_image_container=$(docker create node-homelab:local)
docker cp "$node_image_container:/usr/local/bin/node" ./node-homelab
docker rm "$node_image_container"
sudo install -m 0755 node-homelab /usr/local/bin/node-homelab
```

Run these provisioning commands as root on Alpine. Adapt the numeric group if the Compose user mapping differs.

```sh
addgroup -S -g 11080 nodeipc
adduser -S -D -H -s /sbin/nologin -G nodeipc node-collect
install -d -m 0750 -o root -g nodeipc /etc/node
install -m 0640 -o root -g nodeipc deploy/collector.example.yaml /etc/node/collector.yaml
install -m 0755 deploy/openrc/node-host /etc/init.d/node-host
rc-update add node-host default
rc-service node-host start
```

Configure `network_interfaces` with the physical or bonded interfaces you want to count. Configure `mounts` for exact mountpoints, including network filesystems if desired. The collector’s account needs permission to traverse any configured mountpoint. CPU thermal readings depend on the kernel driver, such as `coretemp` for the ProDesk’s Intel processor. Linux MD arrays are discovered through sysfs. The host must already assemble its own arrays.

```sh
docker compose -f compose.advanced.yml -f deploy/compose.collector.yml up -d --build
```

For SMART health and drive temperatures, install `smartmontools` with `apk add smartmontools`. Run the following on the host as a user with the required device access. Use real device names from the target system.

```sh
/usr/local/bin/node-homelab smart-snapshot -output /var/lib/node-host/smart.json /dev/sda /dev/sdb
```

Schedule it in host cron every 10 minutes. The OpenRC service provisions the snapshot directory with setgid group `nodeipc`. The probe writes an atomic file with only the drive temperature and SMART pass/fail status. Some USB and controller adapters require a device-specific `smartctl` invocation. If yours does, publish the same JSON shape from a host-owned scheduler using `{"time":1700000000,"disks":{"sda":{"temperature":33,"health":"passed"}}}` with the current Unix timestamp. Snapshots older than 30 minutes are ignored. The web container never receives raw block devices.

For a fully native installation, provision `node-web` and `node-docker` as separate non-root service users with primary group `nodeipc`. Install `deploy/openrc/node` and `deploy/openrc/node-docker`. Give only `node-docker` supplementary membership in the daemon socket group and use `database: /var/lib/node/node.db` in `/etc/node/config.yaml`. Set the local hash path to a file readable only by `node-web`. For a native installation without Docker, set `docker_bridge_socket: ""` and omit the bridge service.

## Registering actions

To choose existing scripts directly in the web interface, set `script_directory: /srv/stack/scripts` in the local runner configuration at `/etc/node/runner.yaml`. Enable Actions in the web configuration with `actions_enabled: true`, install the local runner and apply its Compose overlay as described below. Restart the runner when changing its configuration. Open **Actions → Add shortcut** and select a script under **Script or command**. New files appear when you reopen the Actions page. There is no per-script YAML entry for these shortcuts.

Use a dedicated directory containing only scripts approved for NODE. Keep the directory, its parent directories and script files under administrator control, outside `node-run` ownership and write access. Files must be readable and executable by the runner, have a shebang, and use names like `import.sh` (letters, digits, underscores and hyphens before `.sh`). The directory holds up to 1024 entries. Discovery skips symlinks and subdirectories. The runner starts each script from this directory without arguments, with a 30-minute timeout. Its lock is `script-<name-without-.sh>.lock` in the configured lock directory. A cron job that runs the same script can use that lock.

For fixed arguments, custom environments, working directories, timeouts, shared lock names, or SSH targets, register commands in YAML. Merge `deploy/actions.example.yaml` into the runner configuration and replace the sample paths. The executable is an absolute path and arguments are fixed YAML strings. Set environment entries in the command definition if a script needs them, such as `HOME` for its dedicated config. The runner executes the exact argument vector without invoking a shell. Browser users can select scripts or registered commands, set their presentation, confirmation and pin state, and reorder shortcuts.

For a local runner, run these provisioning commands as root. Keep its configuration and executable files writable by the system administrator only.

```sh
adduser -S -D -H -s /sbin/nologin -G nodeipc node-run
install -m 0640 -o root -g nodeipc deploy/runner.example.yaml /etc/node/runner.yaml
install -m 0755 deploy/openrc/node-runner /etc/init.d/node-runner
rc-update add node-runner default
rc-service node-runner start
```

Set `actions_enabled: true`. For commands defined in YAML, register the matching command IDs in NODE’s web configuration. The execution host’s own configuration is authoritative for the executable, args, directory, timeout and lock. Give the runner account only the filesystem and service permissions the registered scripts require. Add the runner overlay alongside the collector overlay if both are used.

```sh
docker compose -f compose.advanced.yml -f deploy/compose.collector.yml -f deploy/compose.runner.yml up -d --build
```

Existing cron entries can obtain the same advisory lock before running the script. Install a compatible `flock` on the execution host if needed. Provision shared lock files and permissions for all participating accounts, and keep the lock location on a local filesystem. Example for the music import command.

```sh
flock -n /var/lib/node-runner/locks/music-import.lock /opt/homelab/scripts/import-music
```

For SSH actions, configure an entry under `action_hosts` in the web configuration and set the matching command’s `target` to that entry. On the target, provision a dedicated non-root SSH account, the NODE binary, and a root-owned runner YAML containing those same command IDs with `target: local`. Restrict the automation key in the server’s `authorized_keys`.

```text
restrict,command="/usr/local/bin/node-homelab runner-stdio -config /etc/node/runner.yaml" ssh-ed25519 AAAA… node-action-automation
```

Use an account whose login shell can invoke the forced command. Enforce the restriction through `sshd_config` too if this account can authenticate by another mechanism. Keep separate runner keys and host key pins on the NODE server. Scripts should keep child processes in their process group and release inherited descriptors. Run metadata persists in SQLite. Output is retained in bounded memory for the most recent completed runs and is discarded when NODE restarts. Scripts should avoid emitting secrets.

## Interactive SSH

Create a separate non-root SSH account with the host permissions you intend the terminal to have. Add its public key on the SSH server and mount its private key and `known_hosts` as server-side secret files readable by NODE. Verify the SSH host key fingerprint through an independent trusted channel before recording it. Use the exact configured address in `known_hosts` and OpenSSH’s bracketed form for nonstandard ports. Set `terminal_enabled: true` and populate `terminal_hosts`. Enable upstream SSH access for the NODE web process only to the configured target hosts.

The terminal uses key authentication and supports up to four tabs. Closing a tab or navigating away closes its SSH connection. Sessions expire after 15 minutes without input, at two hours, or when the NODE authentication session expires, whichever comes first. NODE stores connection metadata in the audit log. It does not record shell input or output. An interactive terminal grants the full authority of its configured SSH account.

## Cloudflare Tunnel and Access

Create a self-hosted Access application for your NODE hostname and restrict its access policy to your administrators. Point the tunnel’s origin at `http://127.0.0.1:8080` when `cloudflared` runs on the server, or reach NODE over a private Docker network when the tunnel is containerized. Keep the app port unpublished on public interfaces. Set `origin: https://node.example.net` to your public URL and set `auth.mode: cloudflare`. Configure the team domain, application AUD tag, and administrator email allowlist in YAML. The server validates signed Access application tokens and fetches keys from the configured team domain. It does not treat email or identity headers as proof of authentication.

For a locally managed tunnel, add the NODE ingress entry before the catch-all entry.

```yaml
ingress:
  - hostname: node.example.net
    service: http://127.0.0.1:8080
  - service: http_status:404
```

The ingress must forward `Cf-Access-Jwt-Assertion`, the original WebSocket `Origin`, and WebSocket upgrades. Reverse proxy limits must allow long streaming responses. Configure any shared ingress rate limits with the knowledge that NODE sees the tunnel as the peer. The PWA installs from a supported browser menu under HTTPS and keeps sensitive responses out of its cache.

## Backups and operation

Back up `config.yaml`, collector and runner configuration, and secrets separately with their existing permissions. Keep secret files outside source control. The database CLI uses SQLite's consistent snapshot and refuses to overwrite an existing backup. Backups contain operational metadata, so keep the snapshot private.

```sh
docker compose exec node /usr/local/bin/node backup -file /data/node-backup.sqlite
docker compose cp node:/data/node-backup.sqlite ./node-backup.sqlite
docker compose stop node
docker compose run --rm --no-deps node restore -file /data/node-backup.sqlite -replace
docker compose up -d
```

Copy a backup back into the data volume before restoring it on a different machine. Run restore with the service stopped and keep a separate copy of the previous database. Restore revokes local sessions. Audit records are stored in SQLite and can be changed by an administrator with filesystem access. Back up the database and use an external audit sink if you require tamper resistance.

Docker Engine access gives the Docker bridge host-level authority. The bridge has an isolated network namespace and a small API surface, but compromise of that process can still expose the Engine socket. Configured scripts and interactive SSH accounts retain the OS permissions you give them. Container logs and script output can contain application secrets. NODE limits their access to administrators. Host collectors rely on Linux procfs and sysfs, and remote filesystem capacity calls can stall if the underlying mount is unresponsive.

## Build and verify

Use Go 1.26 and Node.js 24. The Dockerfile compiles the frontend before embedding it. Do the same for a native build.

```sh
cd ui
npm ci
npm run check
npm test
npm run build
cd ..
CGO_ENABLED=0 go build -buildvcs=false -trimpath -o node-homelab ./cmd/node
go test ./...
```

Run the Playwright suite against a disposable local-auth NODE instance. Set `NODE_E2E_URL` to its exact origin and supply its disposable administrator password through `NODE_E2E_PASSWORD`. Install Playwright Chromium or set `NODE_CHROMIUM` to an existing Chromium binary, then run `npm run test:e2e` from `ui`. Backend tests use disposable files, Unix sockets and loopback SSH/HTTP listeners. Set `NODE_E2E_ACTIONS=1` to exercise a registered `print` fixture that outputs `NODE integration fixture`. Set `NODE_E2E_TERMINAL=1` to exercise a disposable SSH shell configured as the first terminal target.
