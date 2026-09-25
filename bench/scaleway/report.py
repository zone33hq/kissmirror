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


def main():
    run = sys.argv[1]
    env = load_env(run)
    seed = load_json(run, 'seed.json')
    all_legs = legs(run)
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
