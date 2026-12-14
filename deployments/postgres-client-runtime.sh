#!/bin/sh
set -eu

major="$1"
root=/runtime
# The pinned postgres images predate Debian's security updates for libzstd1
# (CVE-2026-124851, HIGH) and glibc (CVE-2026-136270, HIGH). pg_dump and
# pg_restore load both, so install the fixed packages before copying their
# dependency closure; libc-bin moves with libc6. Exact versions keep the image
# reproducible, like the libssl-dev pin in build-postgres-client-libraries.sh,
# and a superseded fix fails the build.
apt-get update -qq
apt-get install -y --no-install-recommends \
    libzstd1=1.5.4+dfsg2-5+deb12u1 \
    libc6=2.36-9+deb12u15 \
    libc-bin=2.36-9+deb12u15
mkdir -p "$root/etc"
# Distroless static's compat lookup needs an absent NSS module; glibc clients
# use its built-in files/DNS providers for local identities and host lookup.
printf 'passwd: files\ngroup: files\nshadow: files\nhosts: files dns\n' > "$root/etc/nsswitch.conf"
for program in pg_dump pg_restore; do
    binary="/usr/lib/postgresql/$major/bin/$program"
    # ldd includes the transitive ELF dependencies and architecture's loader.
    libraries="$(ldd "$binary" | awk '$2 == "=>" && $3 ~ /^\// {print $3} $1 ~ /^\// {print $1}')"
    for path in "$binary" $libraries; do
        if [ "$path" = "$binary" ]; then
            mkdir -p "$root/opt/pgbase/postgresql/$major/bin"
            cp "$path" "$root/opt/pgbase/postgresql/$major/bin/$program"
        else
            cp --parents --dereference "$path" "$root"
        fi
        # Custom source libraries carry their own truthful SPDX/license records.
        case "$path" in /opt/pgbase/postgresql/lib/*) continue ;; esac
        package="$(dpkg-query --search "$path" "$(readlink -f "$path")" 2>/dev/null | head -n 1 | cut -d: -f1)"
        test -n "$package"
        documentation="$root/usr/share/doc/pgbase-postgresql-$major/$package"
        mkdir -p "$documentation" "$root/var/lib/dpkg/status.d"
        cp -L "/usr/share/doc/$package/copyright" "$documentation/copyright"
        dpkg-query --status "$package" > "$root/var/lib/dpkg/status.d/$package"
    done
done
