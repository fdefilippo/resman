# Node report qualification

This campaign runs the packaged [node report](../../../docs/NODE-REPORT.md) on Rocky Linux 8, 9
and 10 and on Debian 12, and records what it does. Each distribution is a disposable container
with systemd as its first process, the packaged units, SSSD, and one user with a steady load. To
the slice of that user ResMan applies a CPU weight and memory limits. A further container is the
LDAP server.

[scenarios.tsv](scenarios.tsv) lists the scenarios. For each one the harness checks its own
outcome and, unless the scenario stops the daemon on purpose, that enforcement did not notice:
the limits in the cgroup files have the same values once a second, and the control cycles
follow each other after `POLLING_INTERVAL`, started by the ticker, without an error. This shows
that the limits are applied and stay as they are. The load does not reach them, so it does not
show that they hold the user back.

## Local sign-in test

Run `make test-functional-node-report-auth` on a Linux host with Go, CGO, PAM headers,
and a C library compatible with Debian 13. The test uses `sudo podman` and an existing
image. To fetch it once, run `sudo podman pull docker.io/library/debian:13`.

The test starts a disposable container without external networking. It creates local
accounts and a random password inside the container. The unprivileged HTTPS service
and the authentication helper use the packaged Debian PAM files and the container's
NSS database. A test listener replaces systemd socket activation and a synthetic
daemon supplies the host name and access policy.

The test checks a wrong password, an expired account, a user outside the allowed
groups, and membership through both primary and supplementary groups. It then
removes one group from the policy and checks both active sessions. The full
qualification below also exercises systemd, SSSD and LDAP.

## Running the packaged qualification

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

The guests run one after another, so that a run loads the host little. It takes about 40 minutes.
More than five minutes of each guest are the real interval between two checks of a session; other
scenarios run in that time.

## What it may touch

On the host, everything has the prefix `resman-qual-` or is in `/root/resman-qual`. The run
removes exactly those names, also after an error or an interrupt, and it never prunes. No port is
published.

After a lost connection the host ends the run and removes the containers, the network and the
images by itself, but `/root/resman-qual` stays, with the evidence. The same directory is left if
the host or the run is killed. As long as it or one of the containers is there, a next run is
BLOCKED and changes nothing. Remove the rest on the host with

```bash
bash /root/resman-qual/run.sh clean
```

It ends a run only if the recorded process is still that run, not if another process has its
number by now.

`QUAL_KEEP_IMAGES=1` keeps the images for a next run. They have a label with the digest of their
base image and of their script in `images/`, and are built again when that differs. The packages
of the distribution in them are those of the day of the build. A last run without the variable
removes them.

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
- Red Hat Enterprise Linux and Oracle Linux. The Enterprise Linux guests are Rocky Linux.
- The lockout with a PAM profile of Debian itself. Debian ships `pam_faillock` without a profile, so
  the harness writes one in the order of the manual page. The Enterprise Linux guests use the
  `with-faillock` feature of `authselect`.
- That the limits hold a user back. See above.
- Active Directory, FreeIPA and Winbind. The directory is a plain LDAP server behind SSSD.
- arm64 and Ubuntu.
- An outage of the LDAP server itself. The scenarios stop SSSD.
- A browser. `curl` takes its place.

## Retained evidence

One archive is retained: [`r20261227044556`](evidence/r20261227044556/matrix.tsv), an upgrade from
1.43.1-4 to 1.43.1-6 on 2026-12-27. The result is PASS: 30 scenarios in each of Rocky Linux 8, 9 and
10 and Debian 12, in 2,368 seconds with the images built in the same run. `host.txt` has the kernel,
the cgroup setup and the limits of the guests.

`request.txt` has the digests of the packages, of the base images and of the harness. Its `revision`
is only the `HEAD` of the checkout from which the harness ran, not a statement of the packages. The
harness is that of commit `a4638d0`. The packages 1.43.1-6 were built from a staged copy of revision
`0f2b249` in which `RELEASE` and the `Release` of the RPM were set to 6. The commit itself says 1.
They are identified by their digests, and are not packages of a release.

What the run showed besides:

- The limits of the user changed only in the scenarios that stop or start the daemon on purpose.
  After `kill -9` of the daemon no sample shows other limits.
- With SSSD stopped, a sign-in of a directory account is refused with 401 in all four guests,
  not with 503. A session of such an account goes on.

`host_test.sh` checks that the archive is intact and that its matrix follows from its results.

The run before it, with the same packages, is not retained. Its only failure was `undisturbed` on
Rocky Linux 8, with "no sample of the limits": the window between the start of enforcement and the
upgrade fell between two samples. All 391 samples of that guest showed the expected limits. A window
now opens only once a sample was taken in it.
