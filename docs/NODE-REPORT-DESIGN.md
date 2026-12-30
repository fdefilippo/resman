# Node report dashboard design

Status: approved by the maintainer on 2026-12-26. The daemon serves the live state and
the history on its report socket, `resman-report authenticate` checks one sign-in, and
`resman-report serve` offers sign-in, sign-out and all pages with their CSV files over
HTTPS. The `resman` RPM and DEB carry both, with their units and PAM files.

Statements marked **[proposal]** are design calls made by the author of this document and
accepted with it, not requirements the maintainer stated first.

## Intent

An operator of one ResMan host opens a web page on that host, signs in with a system
account, and reads what ResMan observed and decided: which users consumed CPU and memory,
when CPU, memory and I/O limits applied, and why. No Prometheus, Grafana or MCP client
is needed.

Requirements stated by the maintainer:

- one dashboard per ResMan host, not a central one;
- strictly read-only, for reporting;
- interface built with [Tabler](https://github.com/tabler/tabler), htmx 4 and
  go-echarts charts;
- system PAM authentication, authorised by groups named in a new configuration key;
- a separate service in this repository (approach B below), on a dedicated branch.

## Goals, non-goals and anti-goals

Goals:

- current state, per-user CPU and memory over a period, decisions with their reasons, and
  sampled process activity, readable in a browser;
- the same data downloadable as CSV and printable from the browser **[proposal]**;
- unknown or missing measurements shown as unknown, never as zero.

Non-goals: editing configuration, activating or releasing limits, multi-host views,
alerting, scheduled or mailed reports, PDF generation, per-user self-service views, a
public API. Multi-host operation and configuration editing remain the scope of the
separate `resman-console` product.

Anti-goals, any of which makes this a failure even if the pages work:

- a fault, overload or compromise of the report affects enforcement;
- the daemon process loads PAM modules or serves HTML;
- hosts that do not want the report receive a new listener.

## Approaches considered

| Approach | Trade-off | Outcome |
|---|---|---|
| A. Listener inside the daemon | Least code and direct data access, but PAM modules and browser traffic enter the root process that enforces limits; a crashing module stops enforcement | Rejected |
| B. Separate service in this repository | Isolated from enforcement and optional; more parts to build and test | **Chosen by the maintainer** |
| C. Cockpit module | Login, sessions and TLS already exist, but Cockpit becomes a prerequisite and the group key and Tabler fit poorly | Rejected |

## Processes and trust boundaries

```text
browser --HTTPS--> resman-report.service           user resman, no capability
                     |            |
                     |            +--unix socket--> resman-report-auth@.service
                     |                              root, one short process per check, PAM
                     |                                         |
                     +--------------unix socket----------------+--> resman.service
                                    typed, read-only                (enforcement daemon)
```

`resman-report` is one new binary with two subcommands, `serve` and `authenticate`. It
is the only binary linked with libpam. It uses `github.com/msteinert/pam/v2`
(BSD-2-Clause) **[proposal]**.

### Report socket in the daemon

- The daemon listens on `/run/resman-report/daemon.sock` only while
  `REPORT_ALLOWED_GROUPS` is not empty. It creates the directory itself, so early boot
  ordering is unaffected.
- Authorisation uses kernel peer credentials (`SO_PEERCRED`), never socket mode alone.
  UID 0 and the `resman` system user are accepted; any other peer is closed
  before a request is read. The user is resolved when a connection arrives. The daemon has no `CAP_CHOWN`, so
  the design does not depend on changing socket ownership.
- The protocol is HTTP/1.1 with JSON bodies, `GET` only, under `/v1/`. Request size,
  response size, row counts, concurrent connections and deadlines are bounded. At most
  half of the 16 connections serve history, so sign-ins and status never wait for it.
- Opening the socket is an optional feature boundary (Rules 8 and 12): failure is
  reported in the log and in readiness details, and never stops enforcement.
- Handlers read existing observation surfaces. They never start a decision sample,
  advance a decision baseline or hold a state lock during I/O (Rules 15 and 20).
  Repeated page loads share one observation refresh per cache lifetime.

### Web service

`resman-report serve` runs as the `resman` system user with an empty capability
set and a strict systemd sandbox. It cannot read the daemon configuration, maps, database or
`/etc/shadow`. The unit is ordered after `resman.service` but does not require it, start
it or stop it.

The listener settings come from the daemon, so the service cannot listen until the
report socket answers. If the socket is absent at start, the process logs the reason and
exits with a temporary failure; systemd retries every 10 seconds without a start limit
**[proposal]**. It signals readiness only once its HTTPS listener is open. If the daemon
disappears later, the service keeps running and signed-in users see "ResMan is not
reachable", not empty tables.

The report is for one to three people at a time, so the process accepts 16 connections, a
constant and not a configuration key. Further ones wait in the queue of the kernel until
others end, and the descriptors for the daemon and for access checks stay free. The TLS
handshake, the request headers and the idle time between requests are limited to 5 seconds
each, so that a connection that is not in use soon leaves its place.

One connection can have 24 requests in progress. Each request can hold a socket to the
daemon, and with Go's default of 250 a single connection could use half of the 512
descriptors of the service. With 24 on all 16 connections a test counted 407. The journal
gets one line in a minute about failed handshakes and invalid HTTP/2 data, with the number
of the others. Anyone who reaches the port can cause these messages.

### Authentication service

`resman-report-auth.socket` uses `Accept=yes`: systemd starts one
`resman-report-auth@.service` instance per check, with a bounded number of concurrent
instances. Only the `resman` user can connect. A PAM module that crashes or
hangs affects one check.

A separate root component is necessary. From the `pam_unix` source, an unprivileged
caller verifying another account goes through `unix_chkpwd`, which drops to the
caller's identity on a user mismatch and then cannot read a root-only shadow file.
This is a reading of upstream source, not yet a test result; the functional gate below
must confirm the chosen design on real hosts.

One check performs, in order:

1. fetch the effective allowed groups from the daemon socket;
2. verify the password with `pam_authenticate`, through the PAM service `resman-report`;
3. resolve primary and supplementary groups through NSS and require membership of at
   least one allowed group.

PAM authenticates and NSS authorizes. The check does not call `pam_acct_mgmt`, although PAM
applications normally do. Its rules decide by the name of the PAM service: SSSD with
`access_provider = ad` or `simple`, and FreeIPA with HBAC, refuse accounts or services that no
rule names. The first releases called it, and on such hosts the report refused every user after
the right password, whatever `REPORT_ALLOWED_GROUPS` said. The cost is that account rules do
not restrict the report either, the expiry of a local account included. The operator guide says
so.

A second operation, the recheck, takes the account name that PAM returned at sign-in and the
browser address, and no password. It repeats step 3 for an existing session and does not use
PAM. The address is for the journal only.

The answer is accepted, refused or unavailable. Unavailable means the check could not be
completed, for example because the daemon or directory service did not answer, or a PAM
module is missing. The precise reason goes to the journal, never to the browser.

Sign-in refuses an account whose password is locked. Locking it (`usermod -L`) does not end a
session, and expiring the account (`chage -E 0`) neither ends one nor prevents one. Removing the
account from the allowed groups does both, a session ending at the next recheck. A session
lasts 8 hours at most. NSS can report an outage as an unknown account or as missing groups; the
check then refuses, so a stopped SSSD can end the session of a directory account.

A conversation asking for anything other than one password is refused, so interactive
second factors are unsupported in this version **[proposal]**. A sign-in for which PAM
never asked for the password is refused too. UID 0 cannot sign in **[proposal]**.

The capability set of this unit is fixed by functional evidence. `CAP_DAC_OVERRIDE` reads
`/etc/shadow` on Enterprise Linux and writes the per-user files of `pam_faillock`; with
`CAP_DAC_READ_SEARCH` in its place, failures were lost from the count without a message.
`CAP_CHOWN` lets `pam_faillock` give a new count to its user, and `CAP_AUDIT_WRITE` lets
libpam report to the audit system. The unit names the call that needs each (Rule 12).

## Configuration

All keys live in `/etc/resman/resman.conf`. The daemon stays the only parser, because
environment overrides belong to its unit; it hands effective values to the other two
processes over the report socket.

| Key | Default | Lifecycle | Meaning |
|---|---|---|---|
| `REPORT_ALLOWED_GROUPS` | empty | dynamic | Comma-separated exact group names. Empty disables the report socket and admits nobody |
| `REPORT_BIND_HOST` | `127.0.0.1` | restart-required | Listener address |
| `REPORT_BIND_PORT` | `1975` | restart-required | Listener port, 1024 to 65535 |
| `REPORT_TLS_CERT_FILE` | `/etc/resman/report/tls/server.crt` | restart-required | Certificate chain |
| `REPORT_TLS_KEY_FILE` | `/etc/resman/report/tls/server.key` | restart-required | Private key, readable by the `resman` user through an ACL |

Only the first key was requested; the other four are **[proposal]**. There is no
separate enable flag: the group list plus the systemd unit state are sufficient.

- Group names are exact, not regular expressions. A name unknown to NSS grants nothing
  and is logged; it does not invalidate the daemon configuration, because a directory
  service may be unavailable at boot.
- `REPORT_ALLOWED_GROUPS` is not editable through the MCP configuration editor, so the
  editor credential cannot decide who signs in **[proposal]**.
- Changing a listener or TLS key requires restarting `resman`, then `resman-report`.
- HTTPS is mandatory, loopback included, with TLS 1.2 or later. Missing or unreadable
  TLS material stops `resman-report` with status 78. Only the installer or its TLS helper
  generates certificates.
- History needs `METRICS_DB_ENABLED=true`, which stays `false` by default. When it is
  off, history pages say so and name the key.

## Sessions and browser safety

- Server-side sessions with random identifiers, lost on service restart. They expire
  after 15 minutes idle and 8 hours in total **[proposal]**. Automatic refresh does not
  count as activity. One account has at most 8 sessions: a further sign-in ends its own
  session that has been unused for longest, so no account can sign the others out. The
  service holds at most 256 sessions and then ends the one unused for longest of all.
- Group membership is checked again every 5 minutes and after a
  change of `REPORT_ALLOWED_GROUPS`. A refused check ends the session. An unavailable
  check does not, until 30 minutes have passed since the last accepted one
  **[proposal]**. New sign-ins always need a completed check.
- The web service learns of a changed `REPORT_ALLOWED_GROUPS` from the daemon's status,
  which all sessions share for 5 seconds after it arrives. The first request more than 5
  seconds after the change triggers the check, or later by the time that the daemon took
  for the shared answer, at most 10 seconds. While the
  daemon does not answer, only the 5-minute check and the 30-minute limit apply. A check
  that could not be completed is repeated after 30 seconds at the earliest.
- At most 4 sign-ins and 3 repeated checks run at a time, below the 8 connections of the
  authentication socket. A sign-in above that number is answered as unavailable.
- Cookies use the `__Host-` prefix, `Secure`, `HttpOnly` and `SameSite=Strict`. Login
  and logout, the only `POST` routes, require a CSRF token and a same-origin request.
  `Sec-Fetch-Site` must be `same-origin` when present, and `Origin` must match the `Host`
  header. Because of `no-referrer`, browsers send `Origin: null` with these forms; it
  counts only together with `Sec-Fetch-Site`. A client that sends neither header still
  needs the token.
- One more cookie is open to scripts, without `HttpOnly`. It has a random value, new with
  each CSV file, by which the page learns that the file has arrived. The server never
  reads it.
- Failed logins are throttled per account and per source address in bounded, expiring
  state. There is no global lockout; host policy such as `pam_faillock` still applies.
  The fifth failure of an account, or the twentieth from an address, causes a wait of 1
  second, which doubles up to 60 seconds. Many users can share an address, behind NAT or
  an SSH tunnel, so an address has more attempts. An IPv6 /64 network counts as one
  address, and so does 127.0.0.0/8; account names count without regard to case. A success
  clears the count of the account, not that of the address. When the state is full, an
  entry that makes nobody wait leaves first. An attempt counts as a failure from the
  moment its check begins, so guesses sent together do not pass together; the count is
  taken back if the check is accepted or unavailable. Input that can never be checked,
  such as an empty or oversized field, is refused at once and without counting: that
  answer depends only on the input.
- A refused sign-in is answered no earlier than 5 seconds after its check began. PAM
  delays a wrong password but nothing delays a missing group, so the speed of the answer
  would tell that the password was right. Later waits do not depend on the duration of
  the check either. Three cases are accepted, in which a right password can still be told
  from a wrong one:
  - PAM itself takes longer than 5 seconds for a refusal;
  - during an outage of the directory service, the group check ends as unavailable;
  - someone who occupies the other sign-in slots can see from the "unavailable" answers
    when the slot of one check becomes free. This needs several sign-ins at a time, and
    holding slots longer would make it easier to keep others from signing in.
- The source address is the peer's. `X-Forwarded-For` and similar headers are ignored.
- Content Security Policy allows only same-origin scripts and styles, without
  `unsafe-inline` or `unsafe-eval`; images may also be `data:`, which Tabler's CSS uses.
  Responses use `no-store`, `nosniff`, `frame-ancestors 'none'` and `no-referrer`. The few
  answers that Go's HTTP library writes by itself, for example to a request without `Host`
  or with an unknown `Expect`, carry none of these headers and no content of the report.
- Logins, refusals, logouts and CSV downloads are logged with the account and address.
  Passwords, session identifiers and CSRF tokens are never logged. The typed name of
  a failed sign-in can be a password typed in the wrong field. The web service logs it only
  if it looks like an account name; the authentication service also logs it if the account
  exists. Neither gives another name in its reason. A repeated check logs the canonical
  name of its session. PAM modules write their own logs, which ResMan does not control.

## Pages

The interface is English, following Rule 17. Times use the host time zone, which every
page names. Periods are 24 hours, 7 days, 30 days, 12 months and a custom range.

The sign-in page also has the address of the project, a contact address and the licence.

```text
+----------------------------------------------------------------------+
| ResMan  host01   Overview  Users  Decisions  Processes    anna  Exit |
+----------------------------------------------------------------------+
| Limits ACTIVE since 14:02 | Mode systemd_native | Sample 8 s ago     |
| +-----------+ +-----------+ +---------------+ +--------------------+ |
| | Host CPU  | | Memory    | | Users seen    | | Users limited      | |
| | 81 %      | | 41/64 GB  | | 12            | | 3                  | |
| +-----------+ +-----------+ +---------------+ +--------------------+ |
| Host CPU, % (chart)               CPU by user, cores (chart)         |
| Top users, last 24 hours                      [24h][7d][30d][12m]    |
| user      CPU avg   CPU max  Memory avg  CPU limited  Known samples  |
| rossi     6.2 cores 9.8      12.1 GB     34 %         2880 of 2880   |
| bianchi   1.1 cores 4.0      3.4 GB      0 %          2610 of 2640   |
| Latest decisions                                                     |
| 14:02  ACTIVATE  eligible CPU 81% >= 75% for 90 s     applied        |
+----------------------------------------------------------------------+
```

The Overview reads the live state again every 30 seconds, or at half the longest gap from
which the daemon derives CPU use (`observation_max_gap_seconds` in its status) when that is
shorter, but never more often than every 5 seconds. The history needs long queries, so only
a page about the last 24 hours reads it again, every 5 minutes. For other periods it is as
old as the page, which ends with the session after 15 minutes without activity. The history
requests of a page run one after another, so a page uses one of the 8 places for them. They
share one limit of 40 seconds, or 50 on the Overview, which asks for four: the usage of all
users can take 30 seconds, and each of the others 5. An automatic refresh that finds the
session ended sends the whole page to the sign-in form.

The Overview has two charts for the chosen period, one beside the other: "Host CPU, %", from
the control cycles, and "CPU by user, cores". They have separate requests, and one that fails
leaves a message in the place of its own chart. The host values are kept as long as the
decisions, and a chart of a longer period says so. The line about the state now also has the
version of the daemon.

The latest decisions come from the same request as the Decisions page. Those that kept the
limits as they were, and those that differ from the previous one only in the reason, are left
out. The time is that of the first cycle with the decision.

| Page | Content |
|---|---|
| Overview | Enforcement mode, active limits, host CPU and memory now; charts of the host CPU and of the top users; top users, latest decisions |
| Users | Every user with a process now: CPU, memory, processes, limits in force; sortable. Every observed user over a period: CPU, memory, processes, share of samples with each limit active, known samples; sortable |
| User detail | CPU, memory and processes now, with limits, CPU Points class and I/O counters; CPU, memory, processes and active limits over time |
| Decisions | Changes of state in the terminal control cycles: decision, reason, outcome, block reason, first and latest time |
| Processes | Sampled long-lived processes, with observed coverage and gaps |

The Users table can be sorted by each column. Unknown values are last in both directions,
and equal ones are in UID order. Links to another period keep the order, and the other way
round. The other pages also refresh their history every 5 minutes for the last 24 hours,
and only then.

The table "Now" on the Users page comes before the one of the period. It has every user of the
daemon's current observation, so it works without a history, and each name leads to the page
of the user. It can be sorted by each column with the parameters `now_sort` and `now_order`,
apart from the table of the period, and every link on the page and each refresh keep both
orders. Without them the highest CPU use comes first. Unknown values are last, and equal ones
are in the order of the names. The column of the limits sorts by their number, then CPU before
memory before I/O. Only limits that are observed in force are listed: a requested one is not
(Rule 2). The page of one user starts with the same figures.

These two parts refresh like the live state of the Overview, at the same interval and apart
from the history. A refresh costs one request to the daemon for the users, beside the status
that all sessions share for 5 seconds; neither reads the database. The daemon answers from its
observation cache, so more readers do not make more scans of the processes. Focus and scroll
position survive, and so do the table and the charts of the period. If the daemon does not
answer, only this part says so.

The CPU use of a user needs two observations of a process, as that of the host does. For a
user there is no value of the last control cycle to show instead. The page then says "unknown"
and, in one sentence, why and when the value appears.

The Processes page lists processes that had run for at least one hour when last seen, and
that were observed before the end of the period and after its start. Without that bound
short processes would fill the answer, which has at most 1000 rows. Processes of unknown
runtime are left out, and the page says so. The averages of a process cover all the time
measured, because its summary cannot be divided by period. The daemon returns the processes
seen last, whatever the period. When newer ones fill its answer and none of them is of the
period, the page says that the processes of the period could not be read, not that there
were none, and there is no file.

The Decisions page has one row for each series of consecutive control cycles with the same
state, because a host can repeat one decision for days. The state is the decision, its reason,
the outcome with its stage, kind and cause of failure, the enforcement mode, what was requested and
applied, and the block reason. Measured values do not change it, and neither do figures within
a reason: "waiting 45s" continues "waiting 1m15s". The row has the times of the first and the
latest cycle and their number; everything else is of the latest one. A restart of ResMan begins
a new row, because no cycle covers the time between, and the row says so. The daemon joins the
cycles while it reads them, so that the limit of rows counts changes. The database keeps every
cycle, and the MCP history still returns them one by one.

The page shows at most 1000 rows, from at most 100,000 cycles. The default interval of 30
seconds makes 86,400 in the default retention of 30 days. A link to older ones adds the
parameter `before`: the time in UTC, with nanoseconds, at which the first cycle of the oldest
row finished. The next page has the cycles that finished before it, in the same period. Such a
page is not refreshed, because newer cycles do not change it, and it has a link back to the
latest ones. A link to another period drops the bound. A bound that is not a time or is
after the end of the period gives status 400. One at or before its start is a normal page
without cycles, because the last 24 hours move on. Of cycles that finished in the same
nanosecond, those beyond the limit of a page are not listed.

The live CPU use of the host needs two observations, and only readers of the live state make
them. It is therefore not available on the first look, nor again after a time without any,
until the page refreshes itself. The status then has the host CPU that the latest control
cycle recorded, with its time, and the page states its age. The daemon only reads the record
in memory; it takes no decision sample for the report. The value is unknown if that cycle has
none or began more than two control intervals ago. The age comes from the monotonic clock, so
a change of the system time does not alter it.

The CPU use of the eligible users is unknown in a cycle without a measurement of the host
CPU. The first cycle after a start has no earlier sample to compare with; the daemon stores
zero for these users then, and the entry does not tell this from an idle host.

A UID that is not a number, or that has no process now and no sample in the longest period,
gives status 404. A user without samples in the chosen period has a normal page that says so.

Each table offers a CSV download. The file is read again, so for a period that ends now it
can have newer data than the page. The file of one user has the figures of the four charts,
one row for each interval, and is sent also when the current state of the user is unknown.
Times have their UTC offset, and an unknown value is an empty cell.

- CSV cells that a spreadsheet would interpret as a formula are neutralised with an
  apostrophe, because user and process names are untrusted. The first visible character
  decides, because some programs trim cells: white space, control and invisible characters
  and quotes before `=`, `+`, `-` or `@` do not help. The same holds inside a cell after a
  semicolon, a tab or a line end, where the apostrophe goes directly before the formula:
  `a;=1` becomes `a;'=1`. A spreadsheet that is set to semicolons, as is usual where the
  comma is the decimal sign, or to tabs splits a line there and takes no notice of the
  quotes around our cells. Cells that are plain numbers stay as they are.
- When the daemon returned only a part of the rows, the page says so, the link reads
  "Download CSV (incomplete)" and the file name ends in `_incomplete`. A remark inside the
  file would make it unreadable for other programs, and the name stays with the file.
- The file of older decisions has their bound in its name, to the second, and the log
  entry of the download has it in full, so the file does not pass for the whole period.
- The rows are complete before the answer begins. After an error the browser receives a page
  with an error status, never an empty or partial file. Without a session it goes to the
  sign-in page; the links have no `download` attribute, with which a browser would save that
  page as the file.

In print, the navigation, the period selector and the buttons are hidden, the colours are
those of the light theme and the tables are whole. Host, period and time zone stay.

Requested, applied and eligible states stay separate columns (Rule 2). Gaps break a chart
line. A known sample between two gaps has no line, so it gets a dot in the colour of its
series.

Aggregates are weighted by sample, not by time, matching the existing rollups. The page
shows known samples out of recorded samples and never calls this time coverage. A period
with no row for a user means the user was not recorded; the page does not claim to know
whether the user was absent or ResMan was stopped. Limited shares are given separately
for CPU, memory and I/O, because rollups cannot reconstruct a combined share.

## Data access

Existing MCP handlers are not reused as a transport. A neutral package,
`internal/reportapi`, defines the response types shared by daemon and web service. The
new binary may import only that package and packages without enforcement logic; a
contract check enforces this.

Three limits of the current storage shape the work:

- **One connection.** The database manager uses a single serialised connection, so a
  long report query would delay persistence. File-backed databases get a separate
  read-only connection, which WAL mode supports, with a deadline and at most two
  concurrent queries. The in-memory database keeps the existing serialised path.
- **Row limits.** Thirty days at the default 30-second interval is about 86,000 rows per
  user. New queries aggregate in SQL into a bounded number of time buckets and compute
  the all-user ranking in one statement.
- **Rollups cover only expired raw data.** Periods beyond raw retention combine raw rows
  and hourly rollups using sums and counts, never averages of averages. Decisions,
  process activity, CPU Points class and limit values are not rolled up. Beyond
  `METRICS_DB_RETENTION_DAYS`, 30 by default, pages state that they are unavailable.

Host CPU history comes from the control history, which records whether each value was
measured. The host CPU and load columns of `system_metrics` carry no such marker, so an
old zero may be an unknown value; the report does not chart them.

**I/O history is not stored today.** The database records when I/O limits were active,
but not bytes or operations per user. The first version therefore shows current I/O
counters and the historical share of samples with an I/O limit active, and needs no
schema change. Storing I/O volumes requires a database migration in the daemon, with no
data before the upgrade, and is a separate piece of work **[proposal]**.

## Interface assets

- `@tabler/core` 1.8.6 CSS (MIT), the Tabler icons used (MIT) and `htmx.org` 4.0.2
  (Zero-Clause BSD) are committed with origin, version, checksum and licence, then
  embedded in the binary. There is no CDN request and no Node.js build step. The
  JavaScript of Tabler is left out: no page uses a component that needs it. Its CSS is
  compiled from Bootstrap 5.3.8 (MIT), whose notice is included. The files are served
  without a session, at an address that contains their checksum, and are the only answers
  that a browser may store.
- The CSS, JavaScript and SVG files are compressed with gzip once, at the start, and sent
  so to browsers that accept it: about 350 KB instead of 1.5 MB. Pages are never
  compressed. They hold the form token beside text that a request can influence, so the
  length of a compressed page could give the token away.
- Tabler's customary chart library, ApexCharts, is not used. Its current licence depends
  on the size of the organisation using it, and restricts sublicensing, which does not
  fit a GPL package.
- Charts use [go-echarts](https://github.com/go-echarts/go-echarts) v2.7.3 (MIT), chosen
  by the maintainer, with the Apache ECharts 6.1.0 browser library (Apache-2.0,
  compatible with GPLv3). The `common` build is vendored: about 240 KB compressed,
  against 369 KB for the full build. Its notice file ships with the package.
- go-echarts builds the typed chart options in Go. Its HTML templates are not used,
  because they emit inline scripts and load assets from a remote host by default. The
  server writes the options as escaped JSON in the page, and one small static script
  starts and disposes of charts when htmx replaces a fragment. Options contain data
  only, never JavaScript functions.
- A chart has at most three lines. Lines cross, so every pair of colours must differ,
  also for readers with a red-green colour vision deficiency, and a fourth colour of the
  palette is too close to one of the three.
  The Overview charts up to three users with the highest known CPU averages. When
  the CPU-sum table is truncated, the daemon returns those averages and identities
  in `top_cpu` from the same query before truncation. For a complete table the
  report uses the same ranking function locally. A colour belongs to a UID. When one user
  replaces another, the rest keep theirs, unless two want the same colour.
- ECharts tooltips use the `richText` mode. The default HTML mode writes inline style
  attributes, which the Content Security Policy blocks. go-echarts has no typed field for
  this, so it is set on the option map before encoding.
- Pages use `html/template`. htmx drives fragment replacement and the periodic Overview
  refresh. Links, forms and tables work without JavaScript; charts do not, so every
  chart has its figures in a table on the same page **[proposal]**.
- A link, a form or a CSV download that is not answered within 0.3 seconds covers the page
  with a notice, on the sign-in page too: a modal `<dialog>`, opened by the static script.
  The next page replaces it, and the cookie of a CSV file ends it. The Escape key closes it,
  and so does a button that appears after 10 seconds, because a script does not learn that
  the user stopped the browser. An automatic refresh and a link that leaves the site do not
  show it, and without JavaScript there is none.
- htmx runs without expressions evaluated from attributes, without attribute
  inheritance, history storage or injected indicator styles, in same-origin mode. It
  therefore needs neither `unsafe-eval` nor `unsafe-inline`.

## Packaging and Rule 22

One `resman` RPM or DEB supplies both executables, the systemd units, PAM policies,
manual pages, the operator guide and third-party notices. The optional report
starts only on request. The daemon executable and container image remain independent
of the report and PAM. Rule 22 in [DEVELOPMENT.md](DEVELOPMENT.md) defines the
import boundaries and the packaging tests enforce the installed layout.

The installer grants `resman` traversal of `/etc/resman` and read access to
`/etc/resman/report/tls` with POSIX ACLs. The main configuration, maps, daemon TLS
and database remain private. Setup preserves an existing certificate or generates
a host-specific self-signed pair. See [NODE-REPORT.md](NODE-REPORT.md) for renewal.

## Verification

- Unit and contract tests: empty group list, unknown group, primary and supplementary
  membership, peer-credential refusal, missing database, unknown samples, bucket
  arithmetic across the raw and rollup boundary, CSV neutralisation, session expiry,
  CSRF, throttling bounds.
- Isolation tests: report queries at maximum concurrency do not delay a control cycle or
  database persistence beyond a stated bound; report reads leave decision state
  unchanged; killing either report process leaves enforcement unchanged.
- Architectural checks: the daemon binary does not link libpam, the report binary imports
  no enforcement package, and no route changes state except login and logout.
- Functional tests with the packaged services and real PAM on Enterprise Linux 8, 9 and
  10 and on Debian: local account, SSSD account, wrong password, repeated failures up to
  lockout, locked account, expired account, missing group, group removed during a
  session, daemon stopped before start and during a session.
- Browser tests: no external request, no Content Security Policy violation with charts and
  tooltips in use, no chart left behind after fragment replacement, usable in light and
  dark themes, on a narrow screen and in print.

## Delivery order

Each step leaves the branch releasable, with its tests and documentation.

1. Rule 22 amendment, configuration keys and the daemon report socket with status data.
2. Read-only database connection and aggregated history queries.
3. The `resman-report` binary: authentication service, sessions and login page.
4. Report pages, charts and CSV.
5. RPM and DEB packages, documentation and functional evidence.

## Left to the builder

Internal package layout, exact JSON field names, bucket sizes, query plans, chart options,
visual composition within Tabler, and numeric bounds not stated here, provided each
bound is documented and tested.
