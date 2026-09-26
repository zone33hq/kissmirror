#!/usr/bin/env python3
"""Render a KissMirror benchmark run directory as Markdown.

Reads what run.sh's bench phase captured into out/run-<ts>/:

    run.env                     the run's parameters and the instance types
    seed.json                   what the seed phase generated and filled
    results-<leg>.json          the load generator's own measurement (v 2)
    metrics-<leg>-before.prom   the whole /_metrics document around each leg
    metrics-<leg>-after.prom
    sar-<leg>.log               the server's network counters during the leg
    iostat-<leg>.log            the store volume during the leg
    status-after.json           /status from the admin listener, when it answered

and, for SCENARIO=oci (run.env's scenario=oci), the cold phase's
results-cold.json, metrics-cold-{before,after}.prom, sar-cold.log and
iostat-cold.log, with legs whose classes are manifest and blob rather than
small and large.

A package format's run (SCENARIO=npm, pypi or apt: results with a "pkg"
part) has the same files, with legs whose classes are metadata and file.
It is rendered from what loadgen wrote — the headline, the rows, each
package, the warnings and the working set against the render cache — with
no line that knows one format from another, so a new format needs nothing
here.

The client-side figures come from the load generator; the server-side ones
from the difference between the two /_metrics documents. Both are printed,
because a disagreement between them is exactly what spec §13.2 item 9 is
about. Standard library only.
"""
import json
import os
import re
import sys

LINE = re.compile(r'^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{([^}]*)\})?\s+(\S+)')
LABEL = re.compile(r'([a-zA-Z_][a-zA-Z0-9_]*)="((?:[^"\\]|\\.)*)"')

# Network bandwidth of the instance types this bench documents, in Gbit/s
# (Scaleway Instance API, network.sum_internal_bandwidth, fr-par-1, read on
# 2026-09-23). A type that is not here prints as "?" — add it rather than
# guess, the whole point of the figure is the share of the link it reached.
BANDWIDTH = {
    'POP2-HC-48C-96G': 9.6,
    'POP2-HC-32C-64G': 6.4,
    'POP2-HC-64C-128G': 12.8,
    'COMPUTE3-X48C-96G': 16.0,
    'COMPUTE3-X32C-64G': 8.0,
    'COMPUTE3-X64C-128G': 16.0,
    'POP2-HN-10': 10.0,
    'POP2-HN-5': 5.0,
    'GP1-XL': 10.0,
    'POP2-16C-64G': 3.2,
    'STANDARD3-X16C-64G': 4.0,
}

# The reference node of HA design §8, which the figures are read against.
REFERENCE_GBIT = 10.0
REFERENCE_CORES = 16

# The version of results.json this script reads (loadgen's resultsVersion). A
# v1 file split the mix by request count, so its per-class rows are not
# comparable with a v2 one's; the report says so rather than drawing them as if
# they were the same measurement.
RESULTS_VERSION = 2

# What each row of the per-leg table means. The mix is a share of the clients,
# so each class is a measurement of its own rather than a slice of one stream.
FIGURE_MEANING = (
    '- **small**: metadata service under load — small files answered per second, and the latency of '
    'one, while the large clients keep the link busy.\n'
    '- **large**: the link — what the large clients pulled through the cache. This is the figure HA '
    "design §8's 10 GbE acceptance is read against; its latency is the time of one whole file.\n"
    '- **total**: the two added together (its throughput is the large clients\', its p50 the small '
    "clients'). Nothing is diluted: a client belongs to one class for the whole run.\n"
)


def load_env(run):
    env = {}
    p = os.path.join(run, 'run.env')
    if os.path.exists(p):
        for line in open(p):
            if '=' in line:
                k, v = line.rstrip('\n').split('=', 1)
                env[k] = v
    return env


def load_json(run, name):
    p = os.path.join(run, name)
    if not os.path.exists(p):
        return None
    try:
        return json.load(open(p))
    except ValueError:
        return None


def parse_prom(path):
    """Return {(name, ((label, value), ...)): float}."""
    out = {}
    if not os.path.exists(path):
        return out
    for line in open(path):
        line = line.strip()
        if not line or line.startswith('#'):
            continue
        m = LINE.match(line)
        if not m:
            continue
        name, _, labels, value = m.groups()
        labs = tuple(sorted(LABEL.findall(labels or '')))
        try:
            out[(name, labs)] = float(value)
        except ValueError:
            pass
    return out


def delta(before, after):
    """after − before for every counter-like series."""
    return {k: after[k] - before.get(k, 0.0)
            for k in after if k[0].endswith(('_total', '_bucket', '_sum', '_count'))}


def by_label(d, name, label):
    res = {}
    for (n, labs), v in d.items():
        if n != name or v == 0:
            continue
        key = dict(labs).get(label, '')
        res[key] = res.get(key, 0) + v
    return res


def gauge(snapshot, name):
    return sum(v for (n, _), v in snapshot.items() if n == name)


def human(n):
    n = float(n)
    for unit in ('B', 'KiB', 'MiB', 'GiB', 'TiB'):
        if abs(n) < 1024 or unit == 'TiB':
            return f'{n:.2f} {unit}' if unit != 'B' else f'{int(n)} B'
        n /= 1024
    return f'{n:.2f} TiB'


def gbit(bytes_per_second):
    return bytes_per_second * 8 / 1e9


def counts(d):
    return ' '.join(f'{k or "-"}:{int(v)}' for k, v in sorted(d.items())) or '-'


def sar_summary(path):
    """Average received and transmitted MB/s per interface over the leg."""
    if not os.path.exists(path):
        return {}
    cols, acc = None, {}
    for line in open(path):
        parts = line.split()
        if not parts:
            continue
        if 'IFACE' in parts:
            cols = parts[parts.index('IFACE'):]
            continue
        if not cols or len(parts) < len(cols) + 1 or parts[0] == 'Average:':
            continue
        row = dict(zip(cols, parts[len(parts) - len(cols):]))
        iface = row.get('IFACE', '')
        if iface in ('lo', ''):
            continue
        a = acc.setdefault(iface, {'n': 0, 'rxkB/s': 0.0, 'txkB/s': 0.0})
        try:
            a['rxkB/s'] += float(row.get('rxkB/s', 0))
            a['txkB/s'] += float(row.get('txkB/s', 0))
        except ValueError:
            continue
        a['n'] += 1
    return {k: {'rx': v['rxkB/s'] / v['n'], 'tx': v['txkB/s'] / v['n']}
            for k, v in acc.items() if v['n'] > 0}


def iostat_summary(path):
    """Average r/s, w/s, read MB/s, write MB/s and %util per device."""
    if not os.path.exists(path):
        return {}
    cols, acc = None, {}
    for line in open(path):
        parts = line.split()
        if not parts:
            continue
        if parts[0] == 'Device':
            cols = parts
            continue
        if cols and len(parts) == len(cols) and not parts[0].startswith(('Linux', 'avg')):
            row = dict(zip(cols, parts))
            a = acc.setdefault(row['Device'], {'n': 0, 'r/s': 0.0, 'w/s': 0.0, 'rMB/s': 0.0, 'wMB/s': 0.0, '%util': 0.0})
            a['n'] += 1
            for k in ('r/s', 'w/s', 'rMB/s', 'wMB/s', '%util'):
                try:
                    a[k] += float(row.get(k, 0))
                except ValueError:
                    pass
    return {dev: {k: (v / a['n'] if k != 'n' else v) for k, v in a.items()}
            for dev, a in acc.items() if a['n'] > 1}


def cpu_summary(path):
    """Mean %user + %system over a `sar -u` capture (LC_ALL=C), or None."""
    if not os.path.exists(path):
        return None
    cols, total, n = None, 0.0, 0
    for line in open(path):
        parts = line.split()
        if '%user' in parts and 'CPU' in parts:
            cols = parts[parts.index('CPU'):]
            continue
        if not cols or not parts or parts[0] == 'Average:' or len(parts) < len(cols) + 1:
            continue
        row = dict(zip(cols, parts[len(parts) - len(cols):]))
        if row.get('CPU') != 'all':
            continue
        try:
            total += float(row['%user']) + float(row['%system'])
        except (KeyError, ValueError):
            continue
        n += 1
    return total / n if n else None


def busy_cores(run, name):
    """The server's cores busy over a capture (user + system), and its core
    count, or (None, cores) without a `sar -u` capture."""
    cores = load_env(run).get('server_cores', '')
    cores = int(cores) if cores.isdigit() else None
    share = cpu_summary(os.path.join(run, f'cpu-{name}.log'))
    if share is None or not cores:
        return None, cores
    return share / 100 * cores, cores


def print_cpu(run, name):
    """One line of the server's CPU over a capture, when there is one (runs
    before the CPU capture have none, and their report is unchanged)."""
    busy, cores = busy_cores(run, name)
    if busy is not None:
        print(f'- server CPU (sar -u): {busy:.1f} of {cores} cores busy, user + system, mean over the capture\n')


def legs(run):
    out = []
    for name in ('http', 'https'):
        res = load_json(run, f'results-{name}.json')
        if res:
            out.append((name, res))
    return out


def link_gbit(env):
    server = env.get('server_type', '')
    return BANDWIDTH.get(server)


def print_header(run, env, seed):
    print(f'# KissMirror benchmark, {os.path.basename(run)}\n')
    link = link_gbit(env)
    link_text = f'{link:.1f} Gbit/s' if link else 'unknown bandwidth'
    print(f'- version: `{env.get("version", "?")}`, binary reports `{env.get("kissmirror_version", "?")}`')
    print(f'- server: {env.get("server_type", "?")} ({link_text}, {env.get("server_cores", "?")} cores, '
          f'kernel {env.get("server_kernel", "?")}); client: {env.get("client_type", "?")}')
    print(f'- load: {env.get("clients", "?")} clients, {env.get("duration", "?")}, mix {env.get("mix", "?")} '
          f'(small:large **by client**: each client loops on one class for the whole run)')
    print(f'- tree: {env.get("small", "?")} x {env.get("small_size", "?")} and '
          f'{env.get("large", "?")} x {env.get("large_size", "?")}')
    if seed:
        fill = seed.get('fill') or {}
        print(f'- seed: {seed.get("files", "?")} files, {human(seed.get("bytes", 0))}, filled in '
              f'{fill.get("seconds", 0):.0f} s ({fill.get("misses", 0)} misses, {fill.get("verified", 0)} re-checked as hits)')
    print()
    print('Reference (HA design §8): 16 cores, 64 GiB, 10 GbE, cache hits saturating the link from at '
          'least 200 concurrent clients over plain HTTP; the HTTPS figure measured and published.')
    cores = env.get('server_cores')
    if cores and cores.isdigit() and int(cores) > REFERENCE_CORES:
        print(f'\n> This machine has {cores} cores against the reference\'s {REFERENCE_CORES}. No Scaleway '
              f'instance type pairs 16 cores with a 10 Gbit/s link (the best 16-core types are 3.2 and 4.0 '
              f'Gbit/s), so the link was chosen over the core count. Plain HTTP goes out through sendfile '
              f'and barely uses the cores; the HTTPS figure below encrypts in user space and should be read '
              f'as an upper bound for a 16-core node.')
    print()


def print_summary(env, all_legs):
    link = link_gbit(env)
    print('## Result\n')
    print('| leg | requests/s | throughput | share of the link | p50 | p95 | p99 | errors |')
    print('|---|---:|---:|---:|---:|---:|---:|---:|')
    for name, res in all_legs:
        t = res['total']
        g = gbit(t['bytes_per_second'])
        share = f'{100 * g / link:.0f} % of {link:.1f} Gbit/s' if link else '?'
        print(f'| {name} | {t["requests_per_second"]:.0f} | {g:.2f} Gbit/s | {share} | '
              f'{t["p50_seconds"] * 1000:.2f} ms | {t["p95_seconds"] * 1000:.2f} ms | '
              f'{t["p99_seconds"] * 1000:.2f} ms | {t["errors"]} |')
    print()
    if link:
        print(f'The 10 GbE target of HA design §8 is 1.25 GB/s; this link is {link:.1f} Gbit/s '
              f'({link / REFERENCE_GBIT * 100:.0f} % of the reference).\n')


def row(name, c):
    print(f'| {name} | {c.get("clients", "?")} | {c["requests"]} | {c["requests_per_second"]:.0f} | '
          f'{human(c["bytes"])} | {gbit(c["bytes_per_second"]):.2f} Gbit/s | {c["mean_seconds"] * 1000:.2f} ms | '
          f'{c["p50_seconds"] * 1000:.2f} ms | {c["p95_seconds"] * 1000:.2f} ms | '
          f'{c["p99_seconds"] * 1000:.2f} ms | {c["max_seconds"] * 1000:.2f} ms | {c["errors"]} |')


def print_leg(run, name, res):
    print(f'## Leg {name}\n')
    print(f'- {res["clients"]} clients, {res["seconds"]:.1f} s against `{res["mirror"]}`\n')
    if res.get('v') != RESULTS_VERSION:
        print(f'> This leg\'s `results.json` is version {res.get("v", "?")} and this report reads '
              f'version {RESULTS_VERSION}. Version 1 split the mix by request count, so its per-class '
              f'rows measure something else and must not be compared with a version 2 record.\n')
    print('| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |')
    print('|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|')
    for cls in ('small', 'large'):
        c = res['classes'].get(cls)
        if not c:
            continue
        row(cls, c)
    row('**total**', res['total'])
    print()
    print(FIGURE_MEANING)
    cut = sum(res['classes'].get(cls, {}).get('cut', 0) for cls in ('small', 'large'))
    if cut:
        print(f'- {cut} transfers were still in flight at the deadline and were cut there; the bytes they '
              f'had read are counted, so the throughput is bytes over the duration exactly.\n')
    for sample in res.get('error_samples', [])[:5]:
        print(f'- error: `{sample}`')
    if res.get('error_samples'):
        print()
    print_server_side(run, name, res)


def print_server_side(run, name, res):
    """The mirror's counters, the network and the disk over one leg."""
    before = parse_prom(os.path.join(run, f'metrics-{name}-before.prom'))
    after = parse_prom(os.path.join(run, f'metrics-{name}-after.prom'))
    if after:
        d = delta(before, after)
        results = by_label(d, 'kissmirror_client_requests_total', 'result')
        sources = by_label(d, 'kissmirror_client_response_bytes_total', 'source')
        upstream = by_label(d, 'kissmirror_upstream_requests_total', 'code_class')
        print('The mirror\'s own counters over the same window (spec §11.4):\n')
        print(f'- client requests by result: {counts(results)}')
        by_source = ' '.join(f'{k}:{human(v)}' for k, v in sorted(sources.items()) if v) or '-'
        print(f'- response bytes by source: {by_source}')
        print(f'- upstream requests by class: {counts(upstream)} '
              f'(a run against a filled cache reaches no upstream)')
        print(f'- store: {human(gauge(after, "kissmirror_store_bytes"))} in '
              f'{int(gauge(after, "kissmirror_store_objects"))} objects; '
              f'disk free {human(gauge(after, "kissmirror_disk_free_bytes"))}')
        client_requests = sum(results.values())
        if client_requests and abs(client_requests - res['total']['requests']) > 0.02 * client_requests:
            print(f'- **the mirror counted {int(client_requests)} requests and the clients {res["total"]["requests"]}** '
                  f'(more than 2 % apart; §13.2 item 9 wants them to agree)')
        print()

    net = sar_summary(os.path.join(run, f'sar-{name}.log'))
    if net:
        print('| interface | rx | tx |')
        print('|---|---:|---:|')
        for iface, v in sorted(net.items()):
            print(f'| {iface} | {v["rx"] * 8 / 1e6:.2f} Gbit/s | {v["tx"] * 8 / 1e6:.2f} Gbit/s |')
        print()
    disk = iostat_summary(os.path.join(run, f'iostat-{name}.log'))
    if disk:
        print('| device | r/s | w/s | read MB/s | write MB/s | %util |')
        print('|---|---:|---:|---:|---:|---:|')
        for dev, a in sorted(disk.items()):
            if a['r/s'] + a['w/s'] < 0.5:
                continue
            print(f'| {dev} | {a["r/s"]:.0f} | {a["w/s"]:.0f} | {a["rMB/s"]:.1f} | {a["wMB/s"]:.1f} | {a["%util"]:.0f} |')
        print()
    print_cpu(run, name)


# SCENARIO=oci (bench OCI spec). The rows are named for what a pull asks:
# manifests (tags, indexes, platform manifests) and blobs (configs, layers).
OCI_MEANING = (
    '- **manifest**: every request for a tag, an index or a platform\'s manifest — the metadata of a pull, '
    'and what a runner waits on before the first layer.\n'
    '- **blob**: every config and layer; its throughput is what the link carried to the runners, and its '
    'latency is the time of one whole blob.\n'
    '- **pull-equivalents/s**: the blob throughput in pulls of the set\'s mean size, the figure that does not '
    'depend on the duration; **pulls/s** counts whole pulls only and favours the small images when the heavy ones '
    'cannot finish within the leg (the per-image table and the warnings say when).\n'
)


def oci_of(res):
    """The oci part of a run result (loadgen's results.oci)."""
    return res.get('oci') or {}


def is_oci(run, env, all_legs):
    return (env.get('scenario') == 'oci' or any(res.get('format') == 'oci' for _, res in all_legs)
            or os.path.exists(os.path.join(run, 'results-cold.json')))


def ms(seconds):
    return f'{seconds * 1000:.2f} ms'


def cold_clients(cold):
    """The clients that pulled, and those asked for when spread used fewer."""
    asked, active = cold.get('clients', '?'), cold.get('active_clients', cold.get('clients', '?'))
    if active != asked:
        return f'{asked} clients asked for, {active} pulled'
    return f'{asked} clients'


def print_oci_header(run, env, seed, cold):
    print(f'# KissMirror benchmark, oci, {os.path.basename(run)}\n')
    link = link_gbit(env)
    link_text = f'{link:.1f} Gbit/s' if link else 'unknown bandwidth'
    print(f'- version: `{env.get("version", "?")}`, binary reports `{env.get("kissmirror_version", "?")}`')
    print(f'- server: {env.get("server_type", "?")} ({link_text}, {env.get("server_cores", "?")} cores, '
          f'kernel {env.get("server_kernel", "?")}); client: {env.get("client_type", "?")}')
    print(f'- images: profile `{env.get("profile", "?")}`, {env.get("copies", "?")} cop(ies) in the warm set')
    print(f'- warm: {env.get("clients", "?")} clients, {env.get("duration", "?")} per leg, each a whole pull at a '
          f'time (layers three at a time, as dockerd)')
    # The round actually measured is the cold phase's own: run.env says only
    # what was asked for ("next" when ROUND was left to the tree).
    round_used = cold.get('round', '?') if cold else env.get('round', '?')
    print(f'- cold: round {round_used}, {env.get("cold_clients", "?")} clients, shape '
          f'{env.get("cold_shape", "?")}, on the HTTP listener')
    if seed:
        fill = seed.get('fill') or {}
        print(f'- seed: {seed.get("images", "?")} warm images, {human(seed.get("bytes", 0))} in the tree, filled with '
              f'{fill.get("pulls", 0)} pulls ({fill.get("blobs", 0)} blobs, {fill.get("misses", 0)} misses) in '
              f'{fill.get("seconds", 0):.0f} s; {fill.get("verified", 0)} pulled again with every blob a hit')
    print()
    print('The oci figure is the reference for images (bench OCI spec §1): warm pull-equivalents per second (the '
          'blob throughput in pulls of the set\'s mean size) and the link they fill, and what a pull storm on images '
          'nobody has cached does.')
    cores = env.get('server_cores')
    if cores and cores.isdigit() and int(cores) > REFERENCE_CORES:
        print(f'\n> This machine has {cores} cores against the reference\'s {REFERENCE_CORES} (HA design §8); the '
              f'link was chosen over the core count, as for the raw record.')
    print()


def print_oci_summary(env, all_legs, cold):
    link = link_gbit(env)
    print('## Result\n')
    if all_legs:
        print('| leg | pull-equivalents/s | pulls/s | blob throughput | share of the link | manifest p50 | manifest p99 | '
              'blob p50 | blob p99 | errors |')
        print('|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|')
        for name, res in all_legs:
            o = oci_of(res)
            m = res['classes'].get('manifest', {})
            b = res['classes'].get('blob', {})
            g = gbit(b.get('bytes_per_second', 0))
            share = f'{100 * g / link:.0f} % of {link:.1f} Gbit/s' if link else '?'
            print(f'| {name} | {o.get("pull_equivalents_per_second", 0):.1f} | {o.get("pulls_per_second", 0):.1f} | '
                  f'{g:.2f} Gbit/s | {share} | '
                  f'{ms(m.get("p50_seconds", 0))} | {ms(m.get("p99_seconds", 0))} | '
                  f'{ms(b.get("p50_seconds", 0))} | {ms(b.get("p99_seconds", 0))} | {res["total"]["errors"]} |')
        print()
        for name, res in all_legs:
            for w in oci_of(res).get('warnings') or []:
                print(f'> **Warning** ({name}): {w}.\n')
    if cold:
        over = len(cold.get('over_fetched') or [])
        unfetched = cold.get('unfetched', 0)
        if over:
            verdict = f'**{over} objects fetched from the registry more than once**'
        elif cold.get('failed', 0):
            verdict = f'**{cold["failed"]} pulls failed**'
        elif unfetched:
            verdict = f'**the round was already cached ({unfetched} paths never reached the registry): not a cold figure**'
        else:
            verdict = 'every blob fetched from the registry once'
        print(f'Cold ({cold.get("shape", "?")}, {cold_clients(cold)}): {cold.get("pulls", 0)} pulls, '
              f'{cold.get("failed", 0)} failed, pull p50 {ms(cold.get("pull_p50_seconds", 0))}, '
              f'p95 {ms(cold.get("pull_p95_seconds", 0))}; {verdict}.\n')


def print_cold(run, cold):
    print(f'## Cold round {cold.get("round", "?")}, {cold.get("shape", "?")}\n')
    print(f'- {cold_clients(cold)}, {cold.get("images", "?")} images of profile '
          f'`{cold.get("profile", "?")}` ({cold.get("copies", "?")} cop(ies)), platform {cold.get("platform", "?")}, '
          f'against `{cold.get("mirror", "?")}`\n')
    print('| pulls | failed | pull p50 | pull p95 | pull max | wall | to the clients | from the registry |')
    print('|---:|---:|---:|---:|---:|---:|---:|---:|')
    print(f'| {cold.get("pulls", 0)} | {cold.get("failed", 0)} | {ms(cold.get("pull_p50_seconds", 0))} | '
          f'{ms(cold.get("pull_p95_seconds", 0))} | {ms(cold.get("pull_max_seconds", 0))} | '
          f'{cold.get("seconds", 0):.1f} s | {human(cold.get("client_bytes", 0))} '
          f'({gbit(cold.get("client_bytes_per_second", 0)):.2f} Gbit/s) | {human(cold.get("registry_bytes", 0))} '
          f'({gbit(cold.get("registry_bytes_per_second", 0)):.2f} Gbit/s) |')
    print()
    per_blob = cold.get('fetches_per_blob') or {}
    dist = ', '.join(f'{k} GET(s) × {v} blobs' for k, v in sorted(per_blob.items(), key=lambda kv: int(kv[0])))
    print(f'Upstream fetches per blob ({cold.get("blobs", 0)} blobs): {dist or "none"}; the registry answered '
          f'{cold.get("tag_heads", 0)} HEADs on tags (revalidations, allowed in any number), '
          f'{cold.get("digest_manifest_heads", 0)} on manifests by digest and {cold.get("blob_heads", 0)} on blobs.\n')
    over = cold.get('over_fetched') or []
    if over:
        print('**Deduplication failure**: these paths were answered more than one GET.\n')
        print('| path | GETs |')
        print('|---|---:|')
        for o in over:
            print(f'| `{o["path"]}` | {o["gets"]} |')
        print()
    # A round already cached is said once, by loadgen's own warning below.
    for w in cold.get('warnings') or []:
        print(f'> **Warning**: {w}.\n')
    for sample in (cold.get('error_samples') or [])[:5]:
        print(f'- error: `{sample}`')
    if cold.get('error_samples'):
        print()
    before = parse_prom(os.path.join(run, 'metrics-cold-before.prom'))
    after = parse_prom(os.path.join(run, 'metrics-cold-after.prom'))
    if after:
        d = delta(before, after)
        print('The mirror\'s own counters over the phase (spec §11.4):\n')
        print(f'- client requests by result: {counts(by_label(d, "kissmirror_client_requests_total", "result"))}')
        print(f'- upstream requests by class: {counts(by_label(d, "kissmirror_upstream_requests_total", "code_class"))}')
        up = sum(by_label(d, 'kissmirror_upstream_bytes_total', 'upstream').values())
        print(f'- upstream bytes: {human(up)}; readers that joined a download in flight: '
              f'{int(sum(by_label(d, "kissmirror_download_readers_coalesced_total", "repo").values()))}')
        print()
    net = sar_summary(os.path.join(run, 'sar-cold.log'))
    if net:
        print('| interface | rx | tx |')
        print('|---|---:|---:|')
        for iface, v in sorted(net.items()):
            print(f'| {iface} | {v["rx"] * 8 / 1e6:.2f} Gbit/s | {v["tx"] * 8 / 1e6:.2f} Gbit/s |')
        print()
    print_cpu(run, 'cold')


def print_oci_leg(run, name, res):
    print(f'## Leg {name}\n')
    o = oci_of(res)
    print(f'- {res["clients"]} clients, {res["seconds"]:.1f} s against `{res["mirror"]}`, platform '
          f'{o.get("platform", "?")}, {o.get("images", "?")} warm images of profile `{o.get("profile", "?")}`\n')
    print('| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |')
    print('|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|')
    for cls in ('manifest', 'blob'):
        c = res['classes'].get(cls)
        if c:
            row(cls, c)
    row('**total**', res['total'])
    print()
    print(f'**{o.get("pull_equivalents_per_second", 0):.1f} pull-equivalents/s** (blob bytes per second over the mean '
          f'pull of the set, {human(o.get("mean_pull_bytes", 0))}); whole pulls: {o.get("pulls_per_second", 0):.1f} '
          f'pulls/s ({o.get("pulls", 0)})\n')
    if o.get('per_image'):
        print('| image | pulls | mean | p95 | bytes |')
        print('|---|---:|---:|---:|---:|')
        for im in o['per_image']:
            print(f'| `{im["image"]}` | {im["pulls"]} | {ms(im["mean_seconds"])} | {ms(im["p95_seconds"])} | '
                  f'{human(im["bytes"])} |')
        print()
    for w in o.get('warnings') or []:
        print(f'> **Warning**: {w}.\n')
    print(OCI_MEANING)
    cut = res['total'].get('cut', 0)
    if cut:
        print(f'- {cut} transfers were still in flight at the deadline and were cut there; the bytes they '
              f'had read are counted, so the throughput is bytes over the duration exactly.\n')
    for sample in res.get('error_samples', [])[:5]:
        print(f'- error: `{sample}`')
    if res.get('error_samples'):
        print()
    print_server_side(run, name, res)


def print_cold_lost(run):
    """The cold phase failed before writing its results: say so, with the end
    of its log, rather than leave a record that looks complete without a cold
    figure."""
    print('## Cold phase\n')
    print('**The cold phase failed before writing its results**: this run has no cold figure. '
          'The end of `cold.log`:\n')
    lines = []
    p = os.path.join(run, 'cold.log')
    if os.path.exists(p):
        with open(p, errors='replace') as f:
            lines = f.read().splitlines()[-20:]
    print('```')
    print('\n'.join(lines) if lines else '(no cold.log)')
    print('```\n')


def main_oci(run, env, seed, all_legs):
    cold = load_json(run, 'results-cold.json')
    print_oci_header(run, env, seed, cold)
    # run.sh writes cold_failed=1 when loadgen cold exited non-zero; with no
    # results file, the log is all there is to say why.
    cold_lost = env.get('cold_failed') == '1' and not cold
    if not all_legs and not cold and not cold_lost:
        print('No phase produced results: the run failed before the measurement.')
        return
    print_oci_summary(env, all_legs, cold)
    if cold:
        print_cold(run, cold)
    elif cold_lost:
        print_cold_lost(run)
    for name, res in all_legs:
        print_oci_leg(run, name, res)
    if env.get('https') == '0':
        print('> The HTTPS leg was skipped (HTTPS=0).\n')
    status = load_json(run, 'status-after.json')
    if status:
        print('## /status after the run\n')
        print('```json')
        print(json.dumps(status, indent=1)[:4000])
        print('```')


# The package formats (bench packages spec). The rows are metadata (every
# document an install asks for) and file (every tarball, wheel or .deb). Each
# leg is two runs: the installs' metadata only (results-<leg>-metadata.json),
# whose metadata requests/s is the headline, and whole installs
# (results-<leg>.json), for installs/s and the file throughput, which on the
# cloud the link bounds (review 1 C2).
PKG_MEANING = (
    '- **metadata**: {row}; its requests/s and latency, from the metadata-only run, are the figure these '
    'scenarios exist for.\n'
    '- **file**: every tarball, wheel or package file; its throughput is what the link carried.\n'
    '- **installs/s**: whole installs, every request answered from the cache.\n'
)

# A figure within this share of what the link allows is the link's, not the
# mirror's.
LINK_BOUND_SHARE = 0.90


def pkg_of(res):
    """The package-format part of a run result (loadgen's results.pkg)."""
    return res.get('pkg') or {}


def is_pkg(run, env, all_legs):
    if env.get('scenario') not in (None, '', 'raw', 'oci'):
        return True
    if any(res.get('pkg') for _, res in all_legs):
        return True
    cold = load_json(run, 'results-cold.json')
    return bool(cold) and cold.get('format') not in (None, 'raw', 'oci')


def pkg_format(env, all_legs, cold):
    for _, res in all_legs:
        if res.get('format'):
            return res['format']
    if cold and cold.get('format'):
        return cold['format']
    return env.get('scenario', '?')


def metadata_legs(run):
    """The metadata-only runs, by leg."""
    out = {}
    for name in ('http', 'https'):
        res = load_json(run, f'results-{name}-metadata.json')
        if res:
            out[name] = res
    return out


def cold_installers(cold):
    """The clients that installed, and those asked for when spread used fewer."""
    asked, active = cold.get('clients', '?'), cold.get('active_clients', cold.get('clients', '?'))
    if active != asked:
        return f'{asked} clients asked for, {active} installed'
    return f'{asked} clients'


def link_bytes(env):
    link = link_gbit(env)
    return link * 1e9 / 8 if link else None


def per_request_bytes(c):
    return c['bytes'] / c['requests'] if c and c.get('requests') else 0


def metadata_ceiling(env, res):
    """What the link allows of metadata requests/s: its bytes/s over the mean
    bytes of one metadata request of this run."""
    lb, mean = link_bytes(env), per_request_bytes(res['classes'].get('metadata'))
    return lb / mean if lb and mean else None


def install_ceiling(env, res):
    """What the link allows of installs/s: its bytes/s over the mean bytes of
    one install (metadata and files) of this run, from the completed
    installs' own bytes (installed_bytes). An older result without it falls
    back to all the bytes over the completed installs, which counts the cut
    and failed ones' bytes too and makes the ceiling a little low."""
    lb, p = link_bytes(env), pkg_of(res)
    installs = p.get('installs', 0)
    size = p.get('installed_bytes') or res['total']['bytes']
    return lb / (size / installs) if lb and installs and size else None


def cpu_per_1000(run, tag, res):
    """CPU-seconds of the server per 1000 metadata requests of a run: the
    figure the link does not bound (review 2 I1)."""
    busy, _ = busy_cores(run, tag)
    requests = (res['classes'].get('metadata') or {}).get('requests', 0)
    return busy * res['seconds'] * 1000 / requests if busy is not None and requests else None


def cpu_per_install(run, tag, res):
    busy, _ = busy_cores(run, tag)
    installs = pkg_of(res).get('installs', 0)
    return busy * res['seconds'] / installs if busy is not None and installs else None


def fmt_or(value, pattern):
    return pattern.format(value) if value is not None else '?'


def link_bound(figure, ceiling):
    return ceiling is not None and figure >= LINK_BOUND_SHARE * ceiling


def print_pkg_header(run, env, seed, cold, fmt):
    print(f'# KissMirror benchmark, {fmt}, {os.path.basename(run)}\n')
    link = link_gbit(env)
    link_text = f'{link:.1f} Gbit/s' if link else 'unknown bandwidth'
    print(f'- version: `{env.get("version", "?")}`, binary reports `{env.get("kissmirror_version", "?")}`')
    print(f'- server: {env.get("server_type", "?")} ({link_text}, {env.get("server_cores", "?")} cores, '
          f'kernel {env.get("server_kernel", "?")}); client: {env.get("client_type", "?")}')
    # What was seeded is the seed report's; run.env only repeats it.
    seed = seed or {}
    profile = seed.get('profile_path') or env.get('profile', '?')
    working_set = seed.get('working_set') or env.get('working_set', '?')
    print(f'- packages: profile `{profile}`, working set {working_set} '
          f'({seed.get("copies", "?")} cop(ies) in the warm set)')
    print(f'- warm: {env.get("clients", "?")} clients, {env.get("duration", "?")} per run, two runs a leg: the '
          f'installs\' metadata only, then whole installs, each as its client does it')
    round_used = cold.get('round', '?') if cold else env.get('round', '?')
    print(f'- cold: round {round_used}, {env.get("cold_clients", "?")} clients, shape '
          f'{env.get("cold_shape", "?")}, on the HTTP listener')
    if seed:
        fill = seed.get('fill') or {}
        print(f'- seed: {seed.get("packages", "?")} warm packages, {human(seed.get("bytes", 0))} in the tree, filled with '
              f'{fill.get("installs", 0)} installs ({fill.get("requests", 0)} requests, {fill.get("files", 0)} files, '
              f'{fill.get("misses", 0)} misses) in {fill.get("seconds", 0):.0f} s; {fill.get("verified", 0)} installed '
              f'again with every request a hit')
        statement = (seed.get('render_cache') or {}).get('text')
        if statement:
            print(f'- {statement}')
    print()
    print(f'The {fmt} figure is metadata service (bench packages spec §1): metadata requests per second and their '
          f'latency from the metadata-only runs, inside or beyond the render cache, next to the installs and the file '
          f'throughput of whole installs.')
    cores = env.get('server_cores')
    if cores and cores.isdigit() and int(cores) > REFERENCE_CORES:
        print(f'\n> This machine has {cores} cores against the reference\'s {REFERENCE_CORES} (HA design §8); the '
              f'link was chosen over the core count, as for the raw record.')
    print()


def pkg_cold_verdict(cold):
    over = len(cold.get('over_fetched') or [])
    unfetched = cold.get('unfetched', 0)
    paths = cold.get('paths', 0)
    if over:
        return f'**{over} paths fetched from the upstream more than once**'
    if cold.get('failed', 0) or cold.get('prepare_failed', 0):
        return f'**{cold.get("failed", 0)} installs and {cold.get("prepare_failed", 0)} updates failed**'
    if unfetched and unfetched == paths and not cold.get('unexpected'):
        return f'**the round was already cached ({unfetched} paths never reached the upstream): not a cold figure**'
    if unfetched or cold.get('unexpected'):
        return (f'**{unfetched} of {paths} round paths never reached the upstream, and the upstream answered '
                f'{len(cold.get("unexpected") or [])} paths outside the round: the mirror fetched other paths**')
    return 'every path fetched from the upstream once'


def print_pkg_summary(run, env, all_legs, meta, cold):
    link = link_gbit(env)
    print('## Result\n')
    warnings = []
    if meta:
        print('Metadata only (the headline):\n')
        print('| leg | metadata req/s | p50 | p95 | p99 | link allows | server CPU s / 1000 req | errors |')
        print('|---|---:|---:|---:|---:|---:|---:|---:|')
        for name in ('http', 'https'):
            res = meta.get(name)
            if not res:
                continue
            p, m = pkg_of(res), res['classes'].get('metadata', {})
            ceiling = metadata_ceiling(env, res)
            print(f'| {name} | **{p.get("metadata_requests_per_second", 0):.0f}** | {ms(m.get("p50_seconds", 0))} | '
                  f'{ms(m.get("p95_seconds", 0))} | {ms(p.get("metadata_p99_seconds", 0))} | '
                  f'{f"{ceiling:.0f} req/s" if ceiling else "?"} | '
                  f'{fmt_or(cpu_per_1000(run, f"{name}-metadata", res), "{:.2f}")} | {res["total"]["errors"]} |')
            if link_bound(p.get('metadata_requests_per_second', 0), ceiling):
                warnings.append(f'link-bound ({name}, metadata only): {p.get("metadata_requests_per_second", 0):.0f} '
                                f'metadata requests/s is {100 * LINK_BOUND_SHARE:.0f} % or more of the {ceiling:.0f} '
                                f'the link allows at {human(per_request_bytes(res["classes"].get("metadata")))} a request: '
                                f'this is what the link allowed, not what the mirror can serve')
        print()
    if all_legs:
        print('Whole installs:\n')
        print('| leg | installs/s | link allows | throughput (metadata + files) | share of the link | metadata req/s | '
              'file p99 | server CPU s / install | errors |')
        print('|---|---:|---:|---:|---:|---:|---:|---:|---:|')
        for name, res in all_legs:
            p = pkg_of(res)
            f = res['classes'].get('file', {})
            g = gbit(res['total'].get('bytes_per_second', 0))
            share = f'{100 * g / link:.0f} % of {link:.1f} Gbit/s' if link else '?'
            ceiling = install_ceiling(env, res)
            print(f'| {name} | {p.get("installs_per_second", 0):.1f} | {f"{ceiling:.1f}" if ceiling else "?"} | '
                  f'{g:.2f} Gbit/s | {share} | {p.get("metadata_requests_per_second", 0):.0f} | '
                  f'{ms(f.get("p99_seconds", 0))} | {fmt_or(cpu_per_install(run, name, res), "{:.4f}")} | '
                  f'{res["total"]["errors"]} |')
            if link_bound(p.get('installs_per_second', 0), ceiling):
                warnings.append(f'link-bound ({name}, installs): {p.get("installs_per_second", 0):.1f} installs/s is '
                                f'{100 * LINK_BOUND_SHARE:.0f} % or more of the {ceiling:.1f} the link allows: the '
                                f'installs\' metadata rate here is the link\'s, read the metadata-only figure')
        print()
    for w in warnings:
        print(f'> **Warning**: {w}.\n')
    for name, res in list(meta.items()) + list(all_legs):
        for w in pkg_of(res).get('warnings') or []:
            kind = 'metadata only' if pkg_of(res).get('metadata_only') else 'installs'
            print(f'> **Warning** ({name}, {kind}): {w}.\n')
    if cold:
        print(f'Cold ({cold.get("shape", "?")}{", from a lockfile" if cold.get("lockfile") else ""}, '
              f'{cold_installers(cold)}): {cold.get("installs", 0)} installs, {cold.get("failed", 0)} failed, install p50 '
              f'{ms(cold.get("install_p50_seconds", 0))}, p95 {ms(cold.get("install_p95_seconds", 0))}; '
              f'{pkg_cold_verdict(cold)}.\n')


def print_pkg_cold(run, cold):
    print(f'## Cold round {cold.get("round", "?")}, {cold.get("shape", "?")}\n')
    print(f'- {cold_installers(cold)}, {cold.get("packages", "?")} packages of profile `{cold.get("profile", "?")}` '
          f'({cold.get("copies", "?")} cop(ies)), against `{cold.get("mirror", "?")}` (prefix `{cold.get("prefix", "?")}`)'
          f'{"; the clients asked for the files only, as with a lockfile" if cold.get("lockfile") else ""}\n')
    print('| installs | failed | install p50 | install p95 | install max | wall | to the clients | from the upstream |')
    print('|---:|---:|---:|---:|---:|---:|---:|---:|')
    print(f'| {cold.get("installs", 0)} | {cold.get("failed", 0)} | {ms(cold.get("install_p50_seconds", 0))} | '
          f'{ms(cold.get("install_p95_seconds", 0))} | {ms(cold.get("install_max_seconds", 0))} | '
          f'{cold.get("seconds", 0):.1f} s | {human(cold.get("client_bytes", 0))} '
          f'({gbit(cold.get("client_bytes_per_second", 0)):.2f} Gbit/s) | {human(cold.get("upstream_bytes", 0))} '
          f'({gbit(cold.get("upstream_bytes_per_second", 0)):.2f} Gbit/s) |')
    print()
    per_path = cold.get('fetches_per_path') or {}
    dist = ', '.join(f'{k} GET(s) × {v} paths' for k, v in sorted(per_path.items(), key=lambda kv: int(kv[0])))
    print(f'Upstream fetches per path ({cold.get("paths", 0)} paths): {dist or "none"} — '
          f'{pkg_cold_verdict(cold)}; the upstream answered {cold.get("heads", 0)} HEADs on the round\'s paths.\n')
    over = cold.get('over_fetched') or []
    if over:
        print('**Deduplication failure**: these paths were answered more than one GET.\n')
        print('| path | GETs |')
        print('|---|---:|')
        for o in over:
            print(f'| `{o["path"]}` | {o["gets"]} |')
        print()
    missing, unexpected = cold.get('missing') or [], cold.get('unexpected') or []
    if (missing and len(missing) < cold.get('paths', 0)) or unexpected:
        if missing:
            print('Round paths never fetched: ' + ', '.join(f'`{p}`' for p in missing[:20])
                  + (f' and {len(missing) - 20} more' if len(missing) > 20 else '') + '\n')
        if unexpected:
            print('Upstream requests outside the round: ' + ', '.join(f'`{o["path"]}` × {o["gets"]}' for o in unexpected[:20])
                  + (f' and {len(unexpected) - 20} more' if len(unexpected) > 20 else '') + '\n')
    for w in cold.get('warnings') or []:
        print(f'> **Warning**: {w}.\n')
    for sample in (cold.get('error_samples') or [])[:5]:
        print(f'- error: `{sample}`')
    if cold.get('error_samples'):
        print()
    before = parse_prom(os.path.join(run, 'metrics-cold-before.prom'))
    after = parse_prom(os.path.join(run, 'metrics-cold-after.prom'))
    if after:
        d = delta(before, after)
        print('The mirror\'s own counters over the phase (spec §11.4):\n')
        print(f'- client requests by result: {counts(by_label(d, "kissmirror_client_requests_total", "result"))}')
        print(f'- upstream requests by class: {counts(by_label(d, "kissmirror_upstream_requests_total", "code_class"))}')
        up = sum(by_label(d, 'kissmirror_upstream_bytes_total', 'upstream').values())
        print(f'- upstream bytes: {human(up)}; readers that joined a download in flight: '
              f'{int(sum(by_label(d, "kissmirror_download_readers_coalesced_total", "repo").values()))}')
        print()
    net = sar_summary(os.path.join(run, 'sar-cold.log'))
    if net:
        print('| interface | rx | tx |')
        print('|---|---:|---:|')
        for iface, v in sorted(net.items()):
            print(f'| {iface} | {v["rx"] * 8 / 1e6:.2f} Gbit/s | {v["tx"] * 8 / 1e6:.2f} Gbit/s |')
        print()
    print_cpu(run, 'cold')


def print_pkg_run(run, env, name, res):
    """One run of a leg: its rows, its figure, its packages and its warnings."""
    p = pkg_of(res)
    metadata_only = p.get('metadata_only')
    kind = 'the installs\' metadata only' if metadata_only else 'whole installs'
    print(f'### {kind.capitalize()}\n')
    print(f'- {res["clients"]} clients, {res["seconds"]:.1f} s against `{res["mirror"]}` (prefix `{p.get("prefix", "?")}`), '
          f'{p.get("packages", "?")} warm packages of profile `{p.get("profile", "?")}`')
    statement = (p.get('render_cache') or {}).get('text')
    if statement:
        print(f'- {statement}')
    print()
    print('| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |')
    print('|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|')
    classes = ('metadata',) if metadata_only else ('metadata', 'file')
    for cls in classes:
        c = res['classes'].get(cls)
        if c:
            row(cls, c)
    if not metadata_only:
        row('**total**', res['total'])
    print()
    tag = f'{name}-metadata' if metadata_only else name
    if metadata_only:
        ceiling = metadata_ceiling(env, res)
        allows = f'; the link allows {ceiling:.0f}' if ceiling else ''
        cpu = cpu_per_1000(run, tag, res)
        cpu_text = f'; {cpu:.2f} server CPU-seconds per 1000 metadata requests' if cpu is not None else ''
        print(f'**{p.get("metadata_requests_per_second", 0):.0f} metadata requests/s** (p99 '
              f'{ms(p.get("metadata_p99_seconds", 0))}), with no file on the link{allows}{cpu_text}\n')
    else:
        ceiling = install_ceiling(env, res)
        allows = f'; the link allows {ceiling:.1f}' if ceiling else ''
        cpu = cpu_per_install(run, tag, res)
        cpu_text = f'; {cpu:.4f} server CPU-seconds per install' if cpu is not None else ''
        print(f'**{p.get("installs_per_second", 0):.1f} installs/s** ({p.get("installs", 0)}){allows}, '
              f'{gbit(p.get("file_bytes_per_second", 0)):.2f} Gbit/s of files; their metadata '
              f'{p.get("metadata_requests_per_second", 0):.0f} requests/s{cpu_text}\n')
    rows, head = p.get('per_package') or [], 'package'
    if p.get('per_profile'):
        rows, head = p['per_profile'], 'profile entry (every copy)'
    if rows:
        print(f'| {head} | installs | mean | p95 | bytes |')
        print('|---|---:|---:|---:|---:|')
        for pk in rows:
            copies = f' × {pk["copies"]}' if pk.get('copies', 0) > 1 else ''
            print(f'| `{pk["package"]}`{copies} | {pk["installs"]} | {ms(pk["mean_seconds"])} | {ms(pk["p95_seconds"])} | '
                  f'{human(pk["bytes"])} |')
        print()
    for w in p.get('warnings') or []:
        print(f'> **Warning**: {w}.\n')
    cut = res['total'].get('cut', 0)
    if cut:
        print(f'- {cut} transfers were still in flight at the deadline and were cut there; the bytes they '
              f'had read are counted, so the throughput is bytes over the duration exactly.\n')
    for sample in res.get('error_samples', [])[:5]:
        print(f'- error: `{sample}`')
    if res.get('error_samples'):
        print()


def print_pkg_leg(run, env, name, meta, res):
    print(f'## Leg {name}\n')
    row_text = pkg_of(res or meta).get('metadata_row') or 'every request for a package\'s metadata'
    if meta:
        print_pkg_run(run, env, name, meta)
        print_server_side(run, f'{name}-metadata', meta)
    if res:
        print_pkg_run(run, env, name, res)
        print_server_side(run, name, res)
    print(PKG_MEANING.format(row=row_text))


def main_pkg(run, env, seed, all_legs):
    cold = load_json(run, 'results-cold.json')
    meta = metadata_legs(run)
    fmt = pkg_format(env, all_legs + list(meta.items()), cold)
    print_pkg_header(run, env, seed, cold, fmt)
    cold_lost = env.get('cold_failed') == '1' and not cold
    if not all_legs and not meta and not cold and not cold_lost:
        print('No phase produced results: the run failed before the measurement.')
        return
    print_pkg_summary(run, env, all_legs, meta, cold)
    if cold:
        print_pkg_cold(run, cold)
    elif cold_lost:
        print_cold_lost(run)
    installs = dict(all_legs)
    for name in ('http', 'https'):
        if name in meta or name in installs:
            print_pkg_leg(run, env, name, meta.get(name), installs.get(name))
    if env.get('https') == '0':
        print('> The HTTPS leg was skipped (HTTPS=0).\n')
    status = load_json(run, 'status-after.json')
    if status:
        print('## /status after the run\n')
        print('```json')
        print(json.dumps(status, indent=1)[:4000])
        print('```')


def main():
    run = sys.argv[1]
    env = load_env(run)
    seed = load_json(run, 'seed.json')
    all_legs = legs(run)
    # Before oci: a package format's run has a results-cold.json too.
    if is_pkg(run, env, all_legs):
        main_pkg(run, env, seed, all_legs)
        return
    if is_oci(run, env, all_legs):
        main_oci(run, env, seed, all_legs)
        return
    print_header(run, env, seed)
    if not all_legs:
        print('No leg produced results: the run failed before the measurement.')
        return
    print_summary(env, all_legs)
    for name, res in all_legs:
        print_leg(run, name, res)
    if env.get('https') == '0':
        print('> The HTTPS leg was skipped (HTTPS=0). Spec §13.2 item 10 asks for that figure to be '
              'measured and published, so a recorded result should have it.\n')
    status = load_json(run, 'status-after.json')
    if status:
        print('## /status after the run\n')
        print('```json')
        print(json.dumps(status, indent=1)[:4000])
        print('```')


if __name__ == '__main__':
    main()
