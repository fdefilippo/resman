#!/bin/sh
# Shared steps of the scripts that prepare a Debian package directory. Source this file.

# open_package BINARY ARCH PACKAGE_DIR checks the input, empties the directory and sets
# package_dir to its absolute path.
open_package() {
    case "$2" in
        amd64|arm64) ;;
        *)
            echo "unsupported Debian architecture: $2" >&2
            exit 1
            ;;
    esac
    if [ ! -x "$1" ]; then
        echo "binary not found or not executable: $1" >&2
        exit 1
    fi
    case "$3" in
        ""|"/")
            echo "refusing unsafe package directory: $3" >&2
            exit 1
            ;;
    esac
    mkdir -p "$(dirname -- "$3")"
    package_dir="$(CDPATH='' cd -- "$(dirname -- "$3")" && pwd)/$(basename -- "$3")"
    rm -rf -- "$package_dir"
}

# library_depends NAME prints the packages of the shared libraries that /usr/bin/NAME uses.
library_depends() {
    shlibdeps_dir="${package_dir}.shlibdeps"
    rm -rf -- "$shlibdeps_dir"
    mkdir -p "$shlibdeps_dir/debian"
    cat >"$shlibdeps_dir/debian/control" <<CONTROL
Source: resman
Section: admin
Priority: optional
Maintainer: Francesco Defilippo <francesco@defilippo.org>
Standards-Version: 4.6.2

Package: $1
Architecture: any
Description: $1 dependency calculation
CONTROL
    shlibs=$(
        cd "$shlibdeps_dir" || exit 1
        dpkg-shlibdeps -O -S"$package_dir" -e"$package_dir/usr/bin/$1" -e"$package_dir/usr/bin/resman-report"
    )
    rm -rf -- "$shlibdeps_dir"
    libraries=${shlibs#shlibs:Depends=}
    if [ -z "$libraries" ] || [ "$libraries" = "$shlibs" ]; then
        echo "unable to determine shared library dependencies" >&2
        exit 1
    fi
    printf '%s\n' "$libraries"
}

# close_package TEMPLATE VERSION ARCH DEPENDS writes the control file and the checksums
# and sets every time stamp to SOURCE_DATE_EPOCH.
close_package() {
    installed_size=$(du -sk "$package_dir" | awk '{print $1}')
    sed \
        -e "s/@VERSION@/$2/" \
        -e "s/@ARCH@/$3/" \
        -e "s/@INSTALLED_SIZE@/$installed_size/" \
        -e "s/@DEPENDS@/$4/" \
        "$1" >"$package_dir/DEBIAN/control"

    (
        cd "$package_dir" || exit 1
        find . -type f ! -path './DEBIAN/*' -printf '%P\0' |
            sort -z |
            xargs -0 md5sum >DEBIAN/md5sums
    )

    if [ -n "${SOURCE_DATE_EPOCH:-}" ]; then
        case "$SOURCE_DATE_EPOCH" in
            *[!0-9]*)
                echo "SOURCE_DATE_EPOCH must be an integer" >&2
                exit 1
                ;;
        esac
        find "$package_dir" -print0 |
            xargs -0 touch --no-dereference --date="@$SOURCE_DATE_EPOCH"
    fi
}
