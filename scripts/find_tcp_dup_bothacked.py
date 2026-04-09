#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""Find TCP data (same tcp.seq within same 4-tuple) that appears multiple times
and where at least two appearances were acknowledged (i.e., both transmissions
were seen and both later received ACKs).

Usage: python3 find_tcp_dup_bothacked.py /path/to/file.pcap [...]

Outputs per-pcap CSV: <pcap>_tcpdup_bothacked.csv
"""
import sys
import subprocess
from collections import defaultdict
from pathlib import Path
import csv
import bisect


def ensure_tshark():
    try:
        subprocess.run(["tshark", "-v"], check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    except Exception:
        print("tshark not found; please install it.")
        sys.exit(2)


def extract_packets(pcap_path):
    # fields: frame.number, time, ip.src, ip.dst, tcp.srcport, tcp.dstport, tcp.seq, tcp.len, tcp.flags.ack, tcp.ack
    cmd = [
        "tshark", "-r", str(pcap_path), "-T", "fields",
        "-e", "frame.number",
        "-e", "frame.time_epoch",
        "-e", "ip.src",
        "-e", "ip.dst",
        "-e", "tcp.srcport",
        "-e", "tcp.dstport",
        "-e", "tcp.seq",
        "-e", "tcp.len",
        "-e", "tcp.flags.ack",
        "-e", "tcp.ack",
        "-e", "tcp.analysis.retransmission",
        "-E", "header=n",
        "-E", "separator=,",
    ]
    p = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    out, err = p.communicate()
    if p.returncode != 0:
        print(f"tshark failed: {err.strip()}")
        sys.exit(3)

    data_pkts = defaultdict(list)  # flow -> list of data packet entries
    ack_pkts = defaultdict(dict)   # flow -> dict ack -> earliest ts

    for line in out.splitlines():
        parts = line.split(",")
        # normalize length
        while len(parts) < 11:
            parts.append("")
        fno, ts_s, ip_src, ip_dst, sport, dport, seq_s, len_s, flag_ack, ack_s, retrans_s = [p.strip() for p in parts[:11]]
        if ip_src == "" or ip_dst == "" or sport == "" or dport == "":
            continue
        try:
            ts = float(ts_s) if ts_s else None
        except ValueError:
            ts = None

        flow = (ip_src, ip_dst, sport, dport)

        # collect ACK packets if they carry tcp.ack value
        if ack_s:
            try:
                ack = int(ack_s)
            except ValueError:
                ack = None
            if ts is not None and ack is not None:
                prev = ack_pkts[flow].get(ack)
                if prev is None or ts < prev:
                    ack_pkts[flow][ack] = ts

        # collect data-carrying packets
        try:
            seq = int(seq_s) if seq_s else None
        except ValueError:
            seq = None
        try:
            plen = int(len_s) if len_s else 0
        except ValueError:
            plen = 0

        try:
            fnumber = int(fno) if fno else None
        except ValueError:
            fnumber = None

        retrans = 1 if retrans_s and retrans_s.lower() in ("1", "true") else 0

        if seq is not None and plen > 0 and ts is not None:
            data_pkts[flow].append({
                "frame": fnumber,
                "ts": ts,
                "seq": seq,
                "len": plen,
                "end": seq + plen,
                "retrans": retrans,
            })

    # convert ack dicts to sorted lists (numbers and aligned times) for bisect
    ack_index = {}
    for flow, adict in ack_pkts.items():
        nums = sorted(adict.keys())
        times = [adict[n] for n in nums]
        ack_index[flow] = (nums, times)

    # sort data packets by time too
    for flow in data_pkts:
        data_pkts[flow].sort(key=lambda x: x["ts"])

    return data_pkts, ack_index


def find_ack_for_packet(ack_index, pkt_ts, pkt_end):
    # ack_index: (nums, times) where nums is sorted list of ack numbers,
    # times aligned are earliest ts for that ack number.
    if ack_index is None:
        return None
    nums, times = ack_index
    # find first ack number >= pkt_end
    idx = bisect.bisect_left(nums, pkt_end)
    if idx >= len(nums):
        return None
    # ensure the ack time is after packet ts; ack might be earlier if capture includes out-of-order
    # if earliest ack ts for that ack number is <= pkt_ts, try to find a later ack number
    n = len(nums)
    while idx < n:
        if times[idx] > pkt_ts:
            return times[idx]
        idx += 1
    return None


def analyze(pcap_path):
    print(f"Analyzing {pcap_path}")
    data_pkts, ack_pkts = extract_packets(pcap_path)

    # group by flow+seq
    groups = {}
    for flow, pkts in data_pkts.items():
        # for each pkt, find ack time
        acks = ack_pkts.get(flow, [])
        for pkt in pkts:
            ack_ts = find_ack_for_packet(acks, pkt["ts"], pkt["end"])
            key = (flow, pkt["seq"])
            groups.setdefault(key, []).append({**pkt, "ack_ts": ack_ts})

    # find keys where at least two occurrences and at least two acked
    results = []
    for (flow, seq), occ in groups.items():
        if len(occ) < 2:
            continue
        acked = [o for o in occ if o.get("ack_ts") is not None]
        if len(acked) >= 2:
            # produce all acked pairs
            m = len(acked)
            for i in range(m):
                for j in range(i + 1, m):
                    o1 = acked[i]
                    o2 = acked[j]
                    results.append((flow, seq, o1, o2))

    return results


def write_results(pcap_path, results):
    p = Path(pcap_path)
    out = p.with_name(p.stem + "_tcpdup_bothacked.csv")
    with out.open("w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["flow", "seq", "frame1", "ts1", "len1", "retrans1", "ack_ts1", "frame2", "ts2", "len2", "retrans2", "ack_ts2"])
        for flow, seq, o1, o2 in results:
            flow_s = f"{flow[0]}:{flow[2]} -> {flow[1]}:{flow[3]}"
            w.writerow([
                flow_s,
                seq,
                o1.get("frame"), f"{o1.get('ts'):.9f}", o1.get("len"), o1.get("retrans"), f"{o1.get('ack_ts'):.9f}",
                o2.get("frame"), f"{o2.get('ts'):.9f}", o2.get("len"), o2.get("retrans"), f"{o2.get('ack_ts'):.9f}",
            ])
    return out


def summarize_and_print(out_path, results):
    print(f"Wrote {out_path} with {len(results)} matching pairs")
    if len(results) > 0:
        print("Sample:")
        for idx, (flow, seq, o1, o2) in enumerate(results[:10]):
            flow_s = f"{flow[0]}:{flow[2]} -> {flow[1]}:{flow[3]}"
            print(f"{idx+1}. flow={flow_s} seq={seq} frames={o1['frame']}/{o2['frame']} ts={o1['ts']:.6f}/{o2['ts']:.6f} ack_ts={o1['ack_ts']:.6f}/{o2['ack_ts']:.6f}")


def main():
    if len(sys.argv) < 2:
        print("Usage: find_tcp_dup_bothacked.py file1.pcap [file2.pcap ...]")
        sys.exit(1)
    ensure_tshark()
    for p in sys.argv[1:]:
        results = analyze(p)
        out = write_results(p, results)
        summarize_and_print(out, results)


if __name__ == '__main__':
    main()
