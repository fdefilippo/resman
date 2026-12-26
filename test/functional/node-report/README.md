# Node report qualification

This campaign runs the packaged [node report](../../../docs/NODE-REPORT.md) on Enterprise
Linux 8, 9 and 10 and on Debian 12, and records what it does. Each distribution is a
disposable container with systemd as its first process, the packaged units, SSSD, and one
user whose CPU and memory ResMan really limits. A further container is the LDAP server.

[scenarios.tsv](scenarios.tsv) lists the scenarios. For each one the harness checks its own
outcome and, unless the scenario stops the daemon on purpose, that enforcement did not notice:
the limits in the cgroup files have the same values once a second, and the control cycles
follow each other after `POLLING_INTERVAL`, started by the ticker, without an error.

## Running it

```bash
make test-functional-node-report-unit          # harness contract, no container
make test-functional-node-report-guests \
    RESMAN_REPORT_GUEST_HOST=root@HOST \
    RESMAN_REPORT_PACKAGES=DIRECTORY \
    RESMAN_REPORT_PREVIOUS_PACKAGES=DIRECTORY
```

Each directory holds the RPM files of the three Enterprise Linux releases, the DEB files and a
`SHA256SUMS`. The second one holds an earlier release, from which the guests upgrade.

- This machine needs `sudo podman` with the base images named in `run.sh`. They go to the host
  over SSH, already with the prefix of this harness.
- The host needs root access over SSH, Podman, cgroup v2, network access to the package
  archives, 4 CPUs, 5 GiB of free memory and less than 26 GiB of memory in all: the load must
  exceed 2 % of it.

A run takes about 10 minutes, and 2 to 4 more to build the images. More than five minutes are the
real interval between two checks of a session; other scenarios run in that time.

## What it may touch

On the host, everything has the prefix `resman-qual-` or is in `/root/resman-qual`. The run
removes exactly those names, also after an error, an interrupt or a lost connection, and it
never prunes. If the directory or one of the containers is there already, the run is BLOCKED
and changes nothing; `run.sh clean` in that directory removes the rest of a broken run. No port
is published.

`QUAL_KEEP_IMAGES=1` keeps the images for a next run. A last run without it removes them.

The guests are not privileged: `/proc/sys` of the host stays read-only for them. The load of the
limited user has a UID that a ResMan on the host does not observe by default.

## Results

| Result | Exit status | Meaning |
|---|---|---|
| PASS | 0 | Every scenario passed in every guest |
| FAIL | 1 | At least one scenario did not behave as documented |
| BLOCKED | 77 | None failed, but a guest, a scenario or a precondition is missing |

A scenario without a result line is BLOCKED, never PASS. `build/functional/node-report/RUN/`
then holds `matrix.tsv`, the request, the environment of the host and of each guest, the result
lines, the journal of the report, the control cycles and the samples of the limits.

Passwords and keys are new in every run. They are never an argument of a program, and the last
scenarios search the journal, `/var/log` and the evidence for them.

## What it does not prove

- SELinux in enforcing mode: it is disabled on the host used, and a container shares the kernel.
- The kernels of the distributions. All guests use the kernel of the host.
- Active Directory, FreeIPA and Winbind. The directory is a plain LDAP server behind SSSD.
- arm64 and Ubuntu.
- An outage of the LDAP server itself. The scenarios stop SSSD.
- A browser. `curl` takes its place.

## Retained evidence

One archive is retained: [`r20261226181736`](evidence/r20261226181736/matrix.tsv), packages
1.43.1-3 built from revision `26f84a4`, upgraded from 1.43.1-2, on 2026-12-26. The result is PASS:
30 scenarios in each of Enterprise Linux 8, 9 and 10 (Rocky Linux) and Debian 12, in 515 seconds
with the images built already. `request.txt` has the digests of the packages, of the base images
and of the harness; `host.txt` has the kernel, the cgroup setup and the limits of the guests.

- The limits of the user changed only in the scenarios that stop or start the daemon on purpose.
  After `kill -9` of the daemon no sample shows other limits.
- With SSSD stopped, a sign-in of a directory account is refused with 401 in all four guests,
  not with 503. A session of such an account goes on.

`host_test.sh` checks that the archive is intact and that its matrix follows from its results.

An earlier complete run failed on Enterprise Linux 8 and is not retained. `curl` of Enterprise
Linux 8 and 9 can wait for its whole time limit when a peer closes the connection first, so
`checks.py` now makes these connections itself. In that run a process of the limited user outside
of its slice also made ResMan withdraw the memory limits of the user for five seconds, and the
harness now uses another account. One start of the daemon there lost its first control cycle to a
process that ended while it was read ("UID not found"); the retained run does not show it.
