# Node report

`resman-report` is an optional service in the `resman` package. It shows in a browser what ResMan observed and
decided on one host: users, processes, limits and decisions. Users sign in with their
system account. The report changes neither the configuration nor the limits nor the
history.

It is an internal tool for the few people who look after the host. Do not offer it to the
Internet, and do not put it behind a proxy.

`man resman-report` is the short reference. [The design](NODE-REPORT-DESIGN.md), in the
source repository, explains the reasons.

## What it needs

- Install the `resman` RPM or DEB. The [container image](CONTAINER.md) contains only the daemon.
- Use HTTPS. The installer generates a self-signed certificate for this host.
- `METRICS_DB_ENABLED=true` for everything about the past. It is `false` by default.
  Without it, the report shows only the current state: the host on the Overview, and on the
  page Users everybody who has a process now.

ResMan stores no I/O history: the report shows the current I/O counters of a user, and for
the past only how often an I/O limit was active.

## Enable it

Follow this order. The examples use the group `resman-viewers` and the account `alice`.

1. Install ResMan.

   ```bash
   sudo dnf install ./resman-VERSION.x86_64.rpm
   # or
   sudo apt install ./resman_VERSION_amd64.deb
   ```

   The installation enables and starts nothing.

2. Name the groups whose members may sign in, in `/etc/resman/resman.conf`:

   ```ini
   REPORT_ALLOWED_GROUPS=resman-viewers
   METRICS_DB_ENABLED=true
   ```

3. Create the group and add the accounts. A group of a directory service works too.

   ```bash
   sudo groupadd resman-viewers
   sudo usermod -aG resman-viewers alice
   ```

   Reserve the system account `resman` for the service. Root cannot sign in.

4. Verify the certificate. Installation generates a 3072-bit RSA key and a self-signed
   certificate valid for 365 days. Its subject alternative names include `localhost`,
   the loopback addresses and the host name and fully qualified name when available.
   Check its SHA-256 fingerprint on the host before trusting it. For shared access use
   a certificate issued by a trusted CA for the actual DNS name.

   ```bash
   sudo openssl x509 -in /etc/resman/report/tls/server.crt -noout -fingerprint -sha256 -dates -ext subjectAltName
   ```

   To install your own pair and restore the service ACLs, run

   ```bash
   sudo install -o root -g root -m 0600 server.crt server.key /etc/resman/report/tls/
   sudo /usr/lib/resman/setup-report-tls
   ```

5. Start ResMan, or restart it if it runs, because `METRICS_DB_ENABLED` needs a restart:

   ```bash
   sudo systemctl enable resman
   sudo systemctl restart resman
   ```

6. Start the report:

   ```bash
   sudo systemctl enable --now resman-report.service
   systemctl status resman-report.service
   ```

## First sign-in

The report listens on `https://127.0.0.1:1975` at first. From another computer, use an SSH
tunnel and open `https://127.0.0.1:1975` there:

```bash
ssh -L 1975:127.0.0.1:1975 alice@HOST
```

The browser warns if the certificate does not contain `127.0.0.1`.

When an answer takes longer than 0.3 seconds, the page turns grey and shows that the report is
at work, until the next page or the CSV file arrives. This is so for the sign-in too. The
Escape key removes the notice, and after 10 seconds the button **Hide** does as well; the
browser goes on waiting. The automatic refresh of a page does not show it.

After a new start some figures are missing:

- ResMan computes the CPU use of the host from two observations. On the first look, and after
  a time in which nobody looked, the page shows the value of the last control cycle with its
  age, for example "4 cores · last control cycle, 12 s ago". The live value follows when the
  page refreshes itself, normally after 30 seconds. The value is "unknown" if the last cycle
  has none, as the first one after a start, or if it is older than two intervals between
  cycles: `POLLING_INTERVAL`, or `PSI_FALLBACK_INTERVAL` while PSI events trigger the cycles.
- The history begins when the metrics database is enabled. In a chart, a single known
  sample is a dot, and a break in a line means that no sample is known.

## Who uses the host now

The page Users starts with the table "Now". It lists every observed user who has a process, with
the CPU use in cores, the memory, the number of processes and the limits in force. Whoever uses
most CPU comes first. Select a column heading to sort by it, and again to reverse the order. The
order stays when the table refreshes itself. A name leads to the page of that user, which has the
same figures and the I/O counters. The table does not depend on the chosen period, and it does not
need the metrics database.

The table reads the values again by itself, normally every 30 seconds. ResMan measures the CPU use
of a user between two looks at the processes. On the first look, and after a time in which nobody
looked, it is therefore "unknown". It normally appears at the next refresh.

Memory is "unknown" when any process of the user lacks a usable memory sample. The I/O
counters are "unknown" when any current counter read fails. They return on the next complete
read, even though measuring an I/O rate still requires two consecutive successful reads.

If ResMan does not answer, the table says so. The history that is already on the page stays until
its own refresh, every 5 minutes for the last 24 hours.

The Overview has two charts for the chosen period: the CPU use of the host, in percent of all
cores, and that of up to three users with the highest average, in cores. The chart ranks
all users by the mean of their known CPU samples, breaking ties by ascending UID. Users
with no known CPU sample are omitted from the chart. The Overview table lists up to
1,000 users by the sum of those samples, so a charted user can be outside the table.
The values of the host come
from the control cycles. ResMan keeps them for `METRICS_DB_RETENTION_DAYS`, 30 days by default.

## When the decisions changed

The page Decisions has one row for each change, not one for each control cycle. While ResMan
repeats a decision for the same reason and with the same result, the row stays and only its
"Latest" time and its number of cycles grow. "Since" is the first of these cycles in the chosen
period. The CPU values are those of the latest cycle, and the figures within a reason too. A
restart of ResMan begins a new row.

The CSV file has the same rows, with the columns `first_finished_at`, `finished_at` and
`cycles`.

## What "degraded" means

A `degraded` cycle reached its decision, but a part of its work did not succeed. A `failed` one
reached none. The Overview and the Decisions page show the cause below the result, and
the CSV file has its code in the column `failure_cause`.

| Text | Code | What to do |
|---|---|---|
| user sessions started or ended during the cycle | `topology_changed` | Nothing, if the next cycle succeeds |
| a systemd unit was no longer active, or was replaced | `unit_missing`, `unit_recreated` | The same |
| systemd returned incomplete data about a unit | `malformed_reply` | The same. If it repeats, look for the unit in the log |
| a time limit was exceeded | `timeout` | Check the load of the host at that time |
| systemd could not be reached | `bus_unavailable` | Check `systemctl status` and the D-Bus service |
| the ResMan log has the error | `unclassified` | Search the log at the time of the cycle |

Other causes appear with their own text. "Cause not recorded" marks cycles from before ResMan
1.49.0. The unit or user concerned is only in the log, `/var/log/resman.log` by default.

## Settings

All keys are in `/etc/resman/resman.conf`.

| Key | Default | After a change |
|---|---|---|
| `REPORT_ALLOWED_GROUPS` | empty: nobody may sign in, and the report cannot start | Nothing to do: ResMan reads it again by itself |
| `REPORT_BIND_HOST` | `127.0.0.1` | Restart `resman`, then `resman-report` |
| `REPORT_BIND_PORT` | `1975`, from 1024 to 65535 | The same |
| `REPORT_TLS_CERT_FILE` | `/etc/resman/report/tls/server.crt` | The same |
| `REPORT_TLS_KEY_FILE` | `/etc/resman/report/tls/server.key` | The same |

Group names are exact and separated by commas. A name can contain spaces, as in
`linux admins`. A name that the host does not know admits nobody.

The installer grants `resman` traversal only on `/etc/resman`, read and traversal on
`report` and `report/tls`, and read access to the two TLS files. Check with
`sudo getfacl /etc/resman /etc/resman/report/tls/server.key`. The ACL mask appears
as the group mode bits. The owning group has no access. Keep the main configuration
and maps at `0600`, and the daemon TLS and database directories at `0700`.
The service sandbox hides those paths, home directories and `/run/user`.

Run `sudo /usr/lib/resman/setup-report-tls` after replacing files or resetting permissions.
Installation and upgrades run the same command. It renews an unchanged generated
certificate within 30 days of expiry, reusing the key. If you do not upgrade regularly,
schedule that check yourself. Since 1.47.1 it also repairs duplicate basic constraints
in unchanged generated certificates, even before the renewal window. The certificate
fingerprint changes on repair. It never renews an imported or replaced pair.
For custom paths supply your own permissions and renewal procedure.

The service reads the certificate only when it starts. After a renewal in the same files,
run `sudo systemctl restart resman-report`. This ends all sessions.

## Access from the network

To let other computers connect directly, set the address of one interface, or `0.0.0.0` for
all IPv4 interfaces:

```ini
REPORT_BIND_HOST=192.0.2.10
```

Restart `resman`, then `resman-report`. Open the port in the firewall only for the network
of the people who use the report.

- **At most 16 connections.** The limit is fixed. Further connections wait until others end.
  A browser normally needs one. A connection without a request ends after 5 seconds, so a
  waiting browser usually gets its page after some seconds. Whoever can reach the port can
  also occupy the connections; those that are open and in use go on working.
- **No proxy.** The report ignores headers such as `X-Forwarded-For`. Behind a proxy, all
  users would have the address of the proxy, in the log, in the rules of PAM and in the count of
  failed sign-ins.
- **Browsers.** A browser that does not send the header `Sec-Fetch-Site`, such as Safari
  before 16.4, cannot sign in. The page then says that the request did not come from this
  site.

## Failed sign-ins

After the fifth failure of an account, or the twentieth from one address, further attempts
must wait: 1 second at first, then twice as long after each failure, up to 60 seconds. The
count ends 15 minutes after the latest attempt.

People behind the same NAT address share its count. So do all who use an SSH tunnel, because
they all come from 127.0.0.1. A successful sign-in clears the count of the account, but not
that of the address. Restarting `resman-report` clears all counts and also ends all sessions.

The refusal of a checked password takes at least 5 seconds, whatever its reason. The page
never tells the reason; the journal does. An attempt that must wait is refused at once, and so
is an empty, too long or malformed name or password, which is not checked. The rules of the
host, such as `pam_faillock`, apply in addition and can lock the account.

## Sessions

A session ends after 15 minutes without use, and after 8 hours at the latest. The automatic
refresh of a page does not count as use.

While a session is in use, the service reads the groups of the account again every 5 minutes.
To end the session of a user at the next check, and to prevent a new one, remove the account
from the group:

```bash
sudo gpasswd -d alice resman-viewers
```

- Locking the password with `usermod -L` or `passwd -l` prevents a new sign-in, but does
  **not** end a session.
- Expiring the account with `chage -E 0` does neither. See [Who may sign in](#who-may-sign-in).
- These commands are for local accounts. Change an account of a directory service there.
  SSSD can go on giving the old group membership from its cache, for up to 90 minutes with
  its default settings, so the session can last longer. `sss_cache -u USER` tells SSSD to ask
  again.
- To end all sessions at once, restart `resman-report`.
- If the check cannot be completed, for example because ResMan does not answer, the session
  goes on until 30 minutes after the last successful check. The name service does not always
  tell an outage from an unknown account or group: while SSSD is stopped, a check can also
  end the session of a directory account.

## Who may sign in

Two questions decide, and each has one source:

- **Is the password right?** PAM answers, only at sign-in.
- **Is the account in an allowed group?** The name service (NSS) answers, at sign-in and again
  every 5 minutes. Nothing else authorizes.

ResMan rejects UID 0 before PAM if NSS recognizes the name. After PAM has accepted the
password, ResMan looks up the account name returned by PAM, rejects UID 0 again and reads
the primary and supplementary groups through NSS. It compares their numeric GIDs
with the GIDs of the names in `REPORT_ALLOWED_GROUPS`. One match is sufficient.
An empty member list from `getent group GROUP` can still be consistent with
primary membership. Check `id -G USER` and the GID from `getent group GROUP`.

The PAM service is `resman-report`, in `/etc/pam.d/resman-report`. It includes the common
authentication rules of the host: `password-auth` on Enterprise Linux, `common-auth` on Debian.

ResMan does not run the **account rules** of PAM, the lines that begin with `account`. SSSD, for
example, can admit only the services that its rules name, and would refuse every user of the
report. The report therefore needs no entry in `ad_gpo_map_*`, `simple_allow_*`, an HBAC rule of
FreeIPA or `/etc/security/access.conf`, and these do not restrict it either:

- An account that the host keeps out of other services can sign in to the report if it is in an
  allowed group and its password is right. Choose the groups accordingly.
- An expired local account (`chage -E`) or an expired local password does not prevent a sign-in.
  Remove the account from the group, or lock its password. A directory service can refuse a
  disabled or expired account while it verifies the password; that depends on the service.
- `pam_faillock` counts failures and locks the account as elsewhere, but on Enterprise Linux it
  clears the count in the account rules. A successful sign-in to the report does not clear it;
  one to another service does, and so does `faillock --user USER --reset`.

Whoever changes `/etc/pam.d/resman-report` is responsible for the result, because it decides
which passwords are right. Its `account` lines have no effect. An upgrade does not replace a
changed file, unless you agree when `dpkg` asks.

A sign-in asks for one password. A second factor that needs another question does not work.

During an outage of the directory service, a sign-in can fail although the password is right.
The page then says that signing in is not available, with HTTP status 503. The rules of the host
can also turn the outage into a refusal, which looks like a wrong password, with HTTP status 401.
In our tests, a stopped SSSD had this effect on Enterprise Linux 8, 9 and 10 and on Debian 12. The
journal has the answer of PAM.

## Units and exit codes

| Unit | Purpose |
|---|---|
| `resman-report.service` | The HTTPS service. It runs as the user `resman`, without privileges |
| `resman-report-auth.socket` | Accepts account checks from that service only |
| `resman-report-auth@.service` | One check, as root. It ends after the answer |

The report never starts or stops ResMan, and ResMan works without the report.

- **Exit status 75**: ResMan did not answer. systemd tries again every 10 seconds without a
  limit, so the report starts by itself once ResMan runs and `REPORT_ALLOWED_GROUPS` is set.
- **Exit status 78**: the certificate or the key cannot be used. systemd does not try again.
  Correct the files, then run `sudo systemctl start resman-report`.
- Exit status 1: another failure, for example an address or a port that cannot be opened.
  systemd tries again every 10 seconds.

## Messages and remedies

```bash
journalctl -u resman-report.service -u 'resman-report-auth@*'
```

| Message | Meaning and remedy |
|---|---|
| `Listener settings are not available` | Status 75. Start `resman` and set `REPORT_ALLOWED_GROUPS`. The log of ResMan says if it could not open the report socket |
| `The TLS certificate cannot be used` | Status 78. Check the paths, that the key belongs to the certificate, and that the user `resman` can read both |
| `duplicate extension` with OID `2.5.29.19` | Upgrade to 1.47.1 or later to repair the package-generated certificate, then restart `resman-report`. Ask the issuer to replace a custom certificate |
| `The listener cannot be opened` | Another program has the port, or the host does not have the address in `REPORT_BIND_HOST` |
| `Report access checked`, `outcome=refused` | Check `stage` and `reason` in the authentication service journal. Unknown group names appear in the reason |
| `Report access checked`, `outcome=unavailable` | The check could not be completed. `reason` names PAM, the name service or ResMan |
| `Sign-in unavailable` | The same from the side of the web service, or `resman-report-auth.socket` is not started, or too many people sign in at once. The field `error` names the cause, or the unit whose journal has it |
| `Sign-in throttled` | Too many failures of the account or from its address. Wait |
| `Session ended` | `reason` tells why. If it is only `the account was refused`, the line `Report access checked` with `operation=recheck` has the cause |
| `Session check unavailable` | The repeated check of a user who is signed in could not be completed. The session goes on, until 30 minutes after the last successful check. The line `Report access checked` tells why. If there is none, no check ran, and the field `error` of this line has the cause |
| `ResMan is not reachable` | `resman` has stopped, or `REPORT_ALLOWED_GROUPS` is now empty. The pages come back by themselves |
| `http: TLS handshake error`, or an `http2:` error of a connection | A browser or a scanner broke off, or does not accept the certificate. There is one such line a minute at most; `omitted_since_last` counts the others |

The `stage` field identifies where the check ended. Only the local journal
receives this detail.

| Stage | What to check |
|---|---|
| `pam_auth` | Password authentication and prompts at sign-in. |
| `pam` | PAM setup, account name or transaction errors |
| `nss_identity` | Initial user lookup and UID 0 exclusion |
| `nss_profile` | Canonical account lookup, UID 0 exclusion and group membership retrieval |
| `nss_groups` | Resolution of configured group names |
| `report_groups` | Membership decision against the resolved GIDs. Read `outcome` for the decision |
| `policy`, `request`, `timeout` | Access policy, input or check deadline |

The journal also has every sign-in, sign-out and CSV download, with account and address. A typed
name that does not look like an account is not logged, because it can be a password.

If a page says that ResMan has another version, the usual cause is a process that still runs from
before an update. Restart `resman`, then `resman-report`.

## Upgrade

Install the single `resman` package. See [the upgrade guide](UPGRADING.md) for
migration from the two packages. Check both services with
`systemctl status resman resman-report`. The old TLS files are preserved for review.

## Switch off the report

Run `sudo systemctl disable --now resman-report.service`. This also stops
`resman-report-auth.socket`. Clear `REPORT_ALLOWED_GROUPS` in `/etc/resman/resman.conf`.
An empty `REPORT_ALLOWED_GROUPS=` closes the daemon socket without a restart.
Removing the package would remove the daemon too.
