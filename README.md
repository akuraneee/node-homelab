# Home Server

A Go dashboard for one Alpine Linux host. It reads metrics, runs saved Bash scripts, and opens an interactive SSH terminal as the configured host user.

## One-time setup

1. On Alpine, install Bash and OpenSSH with `apk add bash openssh`. Run `rc-update add sshd default` and `rc-service sshd start`. Choose an ordinary SSH user with access to the scripts you want to run. Add the dashboard key’s **public** half to that account’s `~/.ssh/authorized_keys` and set permissions to `700` on `~/.ssh` and `600` on `authorized_keys`. The Terminal opens that account’s login shell. Set it to `/bin/bash` if you want Bash there too. To use tmux, install it on the host with `apk add tmux`.
2. On the Docker host, generate a dedicated key with `mkdir -m 700 -p ssh` and `ssh-keygen -t ed25519 -N '' -f ssh/id_ed25519`. Copy the Alpine host’s verified SSH public key into `ssh/known_hosts`, with the exact hostname or IP used in `SSH_ADDRESS`. For a nondefault port, use `[host]:port` in the entry. Verify the key fingerprint on the host with `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` before trusting it. On a regular Docker install, give container UID 10001 read access with `sudo chown 10001:10001 ssh/id_ed25519` and `sudo chmod 600 ssh/id_ed25519`. With rootless Docker, use the corresponding mapped host UID. Keep `known_hosts` readable by the container with `chmod 644 ssh/known_hosts`.
3. Copy `.env.example` to `.env`. Use a LAN IP or DNS name in `SSH_ADDRESS` that the **container** can reach, even when Docker and SSH run on the same Alpine server. Build once with `docker compose build`. Run `docker run --rm -it homeserver-dashboard:local hash-password`, enter a password of at least 12 bytes, and paste the resulting bcrypt hash into `APP_PASSWORD_HASH` in **single quotes**. Use `chmod 600 .env`.
4. In your existing Cloudflare Tunnel, route the public hostname to `http://127.0.0.1:3000` and set `APP_ORIGIN` to its exact HTTPS origin, for example `https://home.example.com`. If `cloudflared` runs in Docker, attach both containers to the same existing Docker network and point the tunnel to `http://dashboard:3000`. Preserve the browser Origin and WebSocket upgrade. If using a different published port on the Docker host, point the host-based tunnel to that port.

Start or restart the app with `docker compose up -d`. Action configuration and the newest 100 completed runs live in the `/data` volume. The dashboard retains up to 128 KiB per output stream per run. It keeps metric history in memory.

## Update an existing installation

Run the update from the existing Compose directory once your Git branch includes it.

```sh
git pull --ff-only && docker compose up -d --build dashboard
```

Use the same Compose project name and override files as in the initial deployment. Compose reuses the data volume with saved actions and run history, along with your existing `.env` and SSH keys. If you connected the dashboard to the tunnel network manually with `docker network connect`, reconnect it after Compose recreates the container. Sign in again after the dashboard restarts.

## Monitor storage

**Overview → Storage** shows mounted local filesystems, including the root filesystem, disk capacities and Linux MD software RAID arrays. RAID details include the array level, missing devices, member states and rebuild or check progress when the kernel reports it. Storage refreshes every 15 seconds using the existing SSH account and standard Alpine utilities.

## Save a script button

Open **Scripts → New action**. Give the button a name such as **Run beets indexing** or **Refresh lyrics via LRCLIB**. Choose **Existing file on the host**, enter the absolute path to your own `.sh` file, and save. Or choose **Pasted or uploaded script** to enter or upload a file of up to 512 KiB. Select **Pin to Overview** to add it to the Overview. Bash runs with the SSH user's permissions and starts in that user's home directory.

The embedded terminal uses xterm.js 5.5.0 and its fit addon 0.10.0. The bundled IBM Plex fonts and terminal assets have their license files alongside them.
