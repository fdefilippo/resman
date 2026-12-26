# Third-party files of the ResMan report

These files are embedded in the `resman-report` binary, unchanged. The `resman` binary,
its packages and the container image do not contain them.

| File | Version | Origin | Licence | SHA-256 |
|---|---|---|---|---|
| `tabler.min.css` | 1.8.6 | npm `@tabler/core`, `dist/css/tabler.min.css` | MIT | `cff61f9ab4757ffdaa68a7969c7a44141bd038338c4635eb07c972fc302328bc` |
| `htmx.min.js` | 4.0.2 | npm `htmx.org`, `dist/htmx.min.js` | 0BSD | `fd25ba3fe5e44768756f23862a6daa4f928192199a121e825e882e719bc8aabd` |
| `echarts.common.min.js` | 6.1.0 | npm `echarts`, `dist/echarts.common.min.js` | Apache-2.0 | `61f13280aba3161f77fc801bf5f9c786f55f10432153a0683fc5cc0700b013d5` |
| `licenses/tabler.txt` | 1.8.6 | GitHub `tabler/tabler`, tag `@tabler/core@1.8.6`, `LICENSE` | MIT | `4f88a82d13be3c5c63a12c5631eae914aa4381b6dc17641bf1ab85f3f8f6c8a5` |
| `licenses/bootstrap.txt` | 5.3.8 | npm `bootstrap`, `LICENSE`; `tabler.min.css` is compiled from a copy of its SCSS files | MIT | `4620c84ad5ce8602ff65640ed6b7c8b78ebb9e036584f0ebc1ccc88206a4bb51` |
| `licenses/tabler-icons.txt` | 3.62.0 | npm `@tabler/icons`, `LICENSE` | MIT | `b740a1d46122672da62833e97f7e7c8a13fa85cbc7445b584b297cc00dde93db` |
| `licenses/htmx.txt` | 4.0.2 | npm `htmx.org`, `LICENSE` | 0BSD | `d3d2456f76414f2456104660ebd65aff1c04cd7966b942bdabd63f3cdb316a38` |
| `licenses/echarts.txt` | 6.1.0 | npm `echarts`, `LICENSE` | Apache-2.0 | `634293835b43a6dd2094fa39182a3d9a6b9ca43b7fdb9ac354e8037af2a3093a` |
| `licenses/echarts-NOTICE.txt` | 6.1.0 | npm `echarts`, `NOTICE` | Apache-2.0 | `d491d358344f842685c1b1585970999db65fe30ecf7ef3867af8814f4016c016` |
| `licenses/d3.txt` | 6.1.0 | npm `echarts`, `licenses/LICENSE-d3`; parts of d3 are in `echarts.common.min.js` | BSD-3-Clause | `e1211892da0b0e0585b7aebe8f98c1274fba15bafe47fa1f4ee8a7a502c06304` |
| `licenses/zrender.txt` | 6.1.0 | npm `zrender`, `LICENSE`; it is part of `echarts.common.min.js` | BSD-3-Clause | `a681e9d183c72b4af4856935893805eb48c08f0f5a3f260203db7444c20fb98a` |

`templates/_message.html` contains the paths of two icons of `@tabler/icons` 3.62.0,
`alert-triangle` and `info-circle` (MIT). `echarts.common.min.js` also contains helper
functions of `tslib` (0BSD), whose notice is in the file itself.

Tabler no longer depends on the `bootstrap` package. It keeps the SCSS files of Bootstrap
in `scss/bootstrap` of its own package, without their version. The changelog of
`@tabler/core`, in `core/CHANGELOG.md` at the tag above, names it: "Added Bootstrap 5.3.8
to the core source tree".

## Update

1. Download the package tarball from `registry.npmjs.org` and compare its SHA-512 with
   the `dist.integrity` value of that version. These are the values of the versions above:
   - `@tabler/core` 1.8.6:
     `sha512-r/iISDxfGRsKpm40RXXbhrzIVMMI4j+YkFRaBKNR1pjUqQDj9uec0p1mKXb+gs337N4QJndoHOEcrIFKH8TfWQ==`
   - `@tabler/icons` 3.62.0:
     `sha512-GAnd989Zdn/Vsdddi2qTyMYrAjCcdkU2+Wmct2YCU4VOJEbYO0f4jbK2GnuQLsCFCezcTV/IHe3o8WteVNgSSg==`
   - `htmx.org` 4.0.2:
     `sha512-rt+yUQwgQXLhpMZQZmT97vP9wiThqfTyxsPy60WntlQHKyS0o4uBCbcdNWOTh6n5LCCPuI8WYSQedP1K7xaQlQ==`
   - `bootstrap` 5.3.8, for its licence. Look for a newer version in the changelog of Tabler:
     `sha512-HP1SZDqaLDPwsNiqRqi5NcP0SSXciX2s9E+RyqJIIqGo+vJeN5AJVM98CXmW/Wux0nQ5L7jeWUdplCEf0Ee+tg==`
   - `echarts` 6.1.0:
     `sha512-q0yaFPggC9FUdsWH4blavRWFmxdrIodbkoKNAjJudAI6CA9gNPxHtV2RcZNEepZVlk4yvBYkOkbk6HIVpIyHZA==`
   - `zrender` 6.1.0:
     `sha512-oEGMDB6pOP2S6OwRR4PdVv610zrjnA3Bh+JnSG12fYJlBKjtNAoEb5fSUoCOOINlH96I2fU38/A2UpRKs67xYQ==`
2. Copy the files without running anything of the package.
3. Update the table. `TestVendoredAssets` compares it with the files.
4. Look at every page in a browser with the console open: the Content Security Policy
   must not block anything.
