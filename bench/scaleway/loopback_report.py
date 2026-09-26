#!/usr/bin/env python3
"""results.md of a loopback run (bench/scaleway/loopback.sh).

A run directory holds run.env and one directory per scenario with local.sh's
output (local.log), its exit status (exit), pidstat's samples of the mirror's
and the load generator's CPU (pidstat.log) and the machine's (sar-u.log).
What local.sh prints is kept as it is: its tables and headline lines are
loadgen's own. What this adds is the CPU each side used, in cores, because on
one machine with no link to cap it that is what bounds the figure.
"""
import os
import re
import sys


def load_env(run):
    env = {}
    with open(os.path.join(run, 'run.env')) as f:
        for line in f:
            k, _, v = line.rstrip('\n').partition('=')
            if k:
                env[k] = v
    return env


def read(path):
    try:
        with open(path, errors='replace') as f:
            return f.read()
    except OSError:
        return ''


# The lines of local.sh's output that carry figures: loadgen's tables, its
# bold headlines, the cold phase's fetch count and the working-set statement.
KEEP = re.compile(r'^\s*\||\*\*|Upstream fetches|working set|render cache|installs/s|pulls/s|Gbit/s')


def figures(log):
    return [line.rstrip() for line in log.splitlines() if KEEP.search(line) and not line.startswith('[')]


def cpu(pidstat):
    """Mean and peak cores of the mirror and of the load generator: pidstat's
    %CPU summed over every process of a command at each sample (a phase may
    run several loadgen processes at once), then averaged and maximised over
    the samples where the command was running."""
    per = {'kissmirror': {}, 'loadgen': {}}
    cols = None
    for line in pidstat.splitlines():
        parts = line.split()
        if not parts:
            continue
        if parts[0] == '#':
            cols = parts[1:]
            continue
        if cols is None or len(parts) != len(cols):
            continue
        row = dict(zip(cols, parts))
        cmd = row.get('Command', '')
        if cmd not in per:
            continue
        try:
            v = float(row['%CPU'])
        except (KeyError, ValueError):
            continue
        per[cmd][row['Time']] = per[cmd].get(row['Time'], 0.0) + v
    out = {}
    for cmd, samples in per.items():
        if samples:
            vals = [v / 100 for v in samples.values()]
            out[cmd] = (sum(vals) / len(vals), max(vals))
    return out


def main():
    run = sys.argv[1]
    env = load_env(run)
    print(f'# KissMirror loopback benchmark, {os.path.basename(run.rstrip("/"))}\n')
    print(f'- version: `{env.get("version", "?")}`, {env.get("date", "?")}')
    print(f'- machine: {env.get("machine_type", "?")} ({env.get("cores", "?")} cores, kernel {env.get("kernel", "?")}); '
          f'mirror pinned to CPUs {env.get("mirror_cpus", "?")}, load generator to {env.get("client_cpus", "?")}')
    print(f'- {env.get("duration", "?")} per measured run; scenarios: {env.get("scenarios", "?")}\n')
    print('Mirror and clients share one machine over loopback: no link caps these figures, and what bounds them is '
          'the software on the mirror\'s cores. They are the ceiling of one node, not a network figure; the '
          'two-machine records are the 10 GbE ones.\n')
    print('Large files (raw, oci blobs) over loopback move at memory speed: the mirror hands cached pages to the '
          'socket with sendfile and the only real cost is the client\'s copy, so their Gbit/s measure the '
          'machine\'s memory, not a network, and say only that no network card would find the mirror short. '
          'The figures that measure the mirror are its request rates where it does work per request '
          '(npm, pypi and apt metadata), with its CPU.\n')
    for s in env.get('scenarios', '').split():
        tag = s.replace(':', '-')
        d = os.path.join(run, tag)
        status = read(os.path.join(d, 'exit')).strip() or '?'
        log = read(os.path.join(d, 'local.log'))
        print(f'## {s}\n')
        if status != '0':
            print(f'**This scenario failed (exit {status}).** The end of its log:\n')
            print('```')
            print('\n'.join(log.splitlines()[-15:]) or '(no log)')
            print('```\n')
            continue
        c = cpu(read(os.path.join(d, 'pidstat.log')))
        if 'kissmirror' in c:
            m, p = c['kissmirror']
            print(f'- mirror CPU: mean {m:.1f} cores, peak {p:.1f}, of the {env.get("mirror_cpus", "?")} it is pinned to')
        if 'loadgen' in c:
            m, p = c['loadgen']
            print(f'- load generator CPU: mean {m:.1f} cores, peak {p:.1f}')
        print()
        for line in figures(log):
            print(line)
        print()


if __name__ == '__main__':
    main()
