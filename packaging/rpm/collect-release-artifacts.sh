#!/usr/bin/env bash

set -euo pipefail

if (( $# != 2 )); then
	echo "usage: $0 RPMBUILD_DIR OUTPUT_DIR" >&2
	exit 2
fi

rpm_build_dir=$1
output_dir=$2
binary_dir=$rpm_build_dir/RPMS
source_dir=$rpm_build_dir/SRPMS

if [[ ! -d $binary_dir || ! -d $source_dir ]]; then
	echo "RPM build did not produce both RPMS and SRPMS below $rpm_build_dir" >&2
	exit 1
fi

# A version begins with a digit, which tells resman-1.2.3 from resman-report-1.2.3.
shopt -s globstar nullglob
daemon_packages=()
report_packages=()
other_packages=()
for package in "$binary_dir"/**/*.rpm; do
	[[ -f $package ]] || continue
	case "${package##*/}" in
	*.src.rpm) other_packages+=("$package") ;;
	resman-[0-9]*) daemon_packages+=("$package") ;;
	resman-report-[0-9]*) report_packages+=("$package") ;;
	*) other_packages+=("$package") ;;
	esac
done
source_packages=()
for package in "$source_dir"/**/resman-[0-9]*.src.rpm; do
	if [[ -f $package ]]; then
		source_packages+=("$package")
	fi
done

if (( ${#daemon_packages[@]} != 1 || ${#report_packages[@]} != 1 || ${#other_packages[@]} != 0 || ${#source_packages[@]} != 1 )); then
	echo "expected exactly one resman, one resman-report and one source RPM below $rpm_build_dir;" \
		"found ${#daemon_packages[@]} resman, ${#report_packages[@]} resman-report and ${#other_packages[@]} other binary RPMs," \
		"and ${#source_packages[@]} source RPMs" >&2
	exit 1
fi

daemon_name=${daemon_packages[0]##*/}
report_name=${report_packages[0]##*/}
if [[ ${daemon_name#resman-} != "${report_name#resman-report-}" ]]; then
	echo "$daemon_name and $report_name do not have the same version, release and architecture" >&2
	exit 1
fi

if [[ -e $output_dir ]]; then
	if [[ ! -d $output_dir ]]; then
		echo "release output path is not a directory: $output_dir" >&2
		exit 1
	fi
	shopt -s dotglob
	output_entries=("$output_dir"/*)
	if (( ${#output_entries[@]} != 0 )); then
		echo "release output directory is not empty: $output_dir" >&2
		exit 1
	fi
fi

mkdir -p "$output_dir"
cp -- "${daemon_packages[0]}" "${report_packages[0]}" "${source_packages[0]}" "$output_dir/"

printf 'Collected binary RPM: %s\n' "${daemon_packages[0]}" "${report_packages[0]}"
printf 'Collected source RPM: %s\n' "${source_packages[0]}"
