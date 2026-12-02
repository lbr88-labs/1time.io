#!/bin/sh
set -efu

# Split comma- and whitespace-separated CIDRs without pathname expansion.
set -- $(printf '%s' "${REAL_IP_FROM:-}" | tr ',' ' ')
for cidr do
    case "$cidr" in
        *[!0-9A-Fa-f:./]*)
            printf 'Invalid REAL_IP_FROM entry: %s\n' "$cidr" >&2
            exit 1
            ;;
    esac
done

{
    for cidr do
        printf 'set_real_ip_from %s;\n' "$cidr"
    done

    # Check the immediate peer, not the client address resolved from XFF.
    printf '%s\n' 'geo $realip_remote_addr $from_trusted_edge {' '    default 0;'
    for cidr do
        printf '    %s 1;\n' "$cidr"
    done
    printf '%s\n' '}'
} > /etc/nginx/snippets/real-ip.conf
