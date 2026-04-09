#!/usr/bin/env python3
"""Find spurious retransmissions by 'first occurrence was ACKed' rule in an L4 pcap,
then map the pairs to an air (L2) pcap and annotate wlan.fc.retry and radiotap.data_retries.

Usage: python3 first_ack_map_air.py <l4.pcap> <air.pcap> [time_tolerance_ms]

Outputs:
 - <l4_stem>_firstacked_pairs.csv  (pairs found in L4)
 - <l4_stem>_firstacked_mapped_to_<air_stem>_annotated.csv

"""
import csv
import subprocess
import sys
from collections import defaultdict
from pathlib import Path
import bisect


def run_tshark_fields(pcap, fields, display_filter=None):
    cmd = ["tshark", "-r", str(pcap), "-T", "fields"]
    for f in fields:
        cmd += ["-e", f]
    if display_filter:
        cmd += ["-Y", display_filter]
    cmd += ["-E", "header=n", "-E", "separator=,"]
    p = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    out, err = p.communicate()
    if p.returncode != 0:
        print(f"tshark failed: {err.strip()}")
        sys.exit(2)
    return out.splitlines()


def extract_l4(pcap_path):
    fields = ["frame.number", "frame.time_epoch", "ip.src", "ip.dst", "tcp.srcport", "tcp.dstport", "tcp.seq", "tcp.len", "tcp.ack", "tcp.analysis.retransmission"]
    lines = run_tshark_fields(pcap_path, fields)
    data_pkts = defaultdict(list)
    ack_index = defaultdict(dict)
    for line in lines:
        parts = [p.strip() for p in line.split(",", len(fields)-1)]
        while len(parts) < len(fields):
            parts.append("")
        fno_s, ts_s, ips, ipd, sport, dport, seq_s, len_s, ack_s, retrans_s = parts
        if not ips or not ipd or not sport or not dport:
            continue
        try:
            ts = float(ts_s) if ts_s else None
        except ValueError:
            ts = None
        try:
            fno = int(fno_s) if fno_s else None
        except ValueError:
            fno = None
        try:
            seq = int(seq_s) if seq_s else None
        except ValueError:
            seq = None
        try:
            plen = int(len_s) if len_s else 0
        except ValueError:
            plen = 0
        try:
            ack = int(ack_s) if ack_s else None
        except ValueError:
            ack = None
        retrans = 1 if retrans_s and retrans_s.lower() in ("1", "true") else 0
        flow = (ips, ipd, sport, dport)
        if seq is not None and ts is not None:
            data_pkts[flow].append({"frame": fno, "ts": ts, "seq": seq, "len": plen, "end": seq + plen, "retrans": retrans})
        if ack is not None and ts is not None:
            prev = ack_index[flow].get(ack)
            if prev is None or ts < prev:
                ack_index[flow][ack] = ts
    # convert ack_index to sorted lists
    ack_idx = {}
    for flow, ad in ack_index.items():
        nums = sorted(ad.keys())
        times = [ad[n] for n in nums]
        ack_idx[flow] = (nums, times)
    # sort data packets
    for flow in data_pkts:
        data_pkts[flow].sort(key=lambda x: x["ts"])
    return data_pkts, ack_idx


def find_ack_for_packet(ack_index, pkt_ts, pkt_end):
    if ack_index is None:
        return None
    nums, times = ack_index
    idx = bisect.bisect_left(nums, pkt_end)
    n = len(nums)
    while idx < n:
        if times[idx] > pkt_ts:
            return times[idx]
        idx += 1
    return None


def find_first_ack_pairs(data_pkts, ack_idx):
    # returns list of tuples (flow, seq, first_pkt, later_pkt, first_ack_ts)
    results = []
    for flow, pkts in data_pkts.items():
        if len(pkts) < 2:
            continue
        # group by seq
        seq_map = defaultdict(list)
        for p in pkts:
            seq_map[p["seq"]].append(p)
        for seq, occ in seq_map.items():
            occ_sorted = sorted(occ, key=lambda x: x["ts"])
            first = occ_sorted[0]
            later = occ_sorted[1:]
            ack_ts = find_ack_for_packet(ack_idx.get(flow), first["ts"], first["end"])
            if ack_ts is not None:
                # first was acked; any later occurrence counts as spurious retrans
                for l in later:
                    results.append((flow, seq, first, l, ack_ts))
    return results


def extract_air_index(air_pcap):
    fields = ["frame.number", "frame.time_epoch", "ip.src", "ip.dst", "tcp.srcport", "tcp.dstport", "tcp.seq", "tcp.len", "wlan.fc.retry", "radiotap.data_retries"]
    lines = run_tshark_fields(air_pcap, fields)
    air_index = defaultdict(lambda: {"by_seq": defaultdict(list), "all": []})
    for line in lines:
        parts = [p.strip() for p in line.split(",", len(fields)-1)]
        while len(parts) < len(fields):
            parts.append("")
        fno_s, ts_s, ips, ipd, sport, dport, seq_s, len_s, wlan_s, rad_s = parts
        try:
            ts = float(ts_s) if ts_s else None
        except ValueError:
            ts = None
        try:
            fno = int(fno_s) if fno_s else None
        except ValueError:
            fno = None
        try:
            seq = int(seq_s) if seq_s else None
        except ValueError:
            seq = None
        try:
            plen = int(len_s) if len_s else 0
        except ValueError:
            plen = 0
        wlan = True if wlan_s.lower() in ("1", "true") else False if wlan_s else False
        rad = None
        if rad_s != "":
            try:
                rad = int(rad_s)
            except ValueError:
                rad = None
        if not ips or not ipd or not sport or not dport:
            continue
        flow = (ips, ipd, sport, dport)
        entry = {"frame": fno, "ts": ts, "seq": seq, "len": plen, "wlan": wlan, "rad": rad}
        air_index[flow]["all"].append(entry)
        if seq is not None:
            air_index[flow]["by_seq"][seq].append(entry)
    # sort lists
    for flow, d in air_index.items():
        d["all"].sort(key=lambda x: x["ts"] if x["ts"] is not None else 0)
        for seq, lst in d["by_seq"].items():
            lst.sort(key=lambda x: x["ts"] if x["ts"] is not None else 0)
    return air_index


def map_to_air(pair_list, air_index, tol_s=0.1):
    mapped = []
    for flow, seq, first, later, ack_ts in pair_list:
        # try find best match for first and later in air_index[flow]
        flow_index = air_index.get(flow, {"by_seq": {}, "all": []})
        def find_best(pkt):
            best = None
            best_dt = None
            # primary: look up by seq
            seq_list = flow_index["by_seq"].get(pkt["seq"], []) if pkt["seq"] is not None else []
            for c in seq_list:
                if c["len"] == pkt["len"] and c["ts"] is not None and pkt["ts"] is not None:
                    dt = abs(c["ts"] - pkt["ts"])
                    if dt <= tol_s and (best is None or dt < best_dt):
                        best = c
                        best_dt = dt
            # fallback: seq-only in seq_list
            if best is None:
                for c in seq_list:
                    if c["ts"] is not None and pkt["ts"] is not None:
                        dt = abs(c["ts"] - pkt["ts"])
                        if dt <= tol_s and (best is None or dt < best_dt):
                            best = c
                            best_dt = dt
            return best, best_dt

        f_match, f_dt = find_best(first)
        l_match, l_dt = find_best(later)
        mapped.append({
            "flow": flow,
            "seq": seq,
            "l4_first_frame": first["frame"],
            "l4_first_ts": first["ts"],
            "l4_first_end": first["end"],
            "l4_later_frame": later["frame"],
            "l4_later_ts": later["ts"],
            "ack_ts": ack_ts,
            "air_first_frame": f_match["frame"] if f_match else None,
            "air_first_ts": f_match["ts"] if f_match else None,
            "air_first_wlan": f_match["wlan"] if f_match else None,
            "air_first_rad": f_match["rad"] if f_match else None,
            "air_later_frame": l_match["frame"] if l_match else None,
            "air_later_ts": l_match["ts"] if l_match else None,
            "air_later_wlan": l_match["wlan"] if l_match else None,
            "air_later_rad": l_match["rad"] if l_match else None,
            "match_dt_first": f_dt,
            "match_dt_later": l_dt,
        })
    return mapped


def write_csv_pairs(out_csv, pair_list):
    with open(out_csv, "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["flow", "seq", "l4_first_frame", "l4_first_ts", "l4_first_end", "l4_later_frame", "l4_later_ts", "ack_ts"])        
        for flow, seq, first, later, ack_ts in pair_list:
            flow_s = f"{flow[0]}:{flow[2]} -> {flow[1]}:{flow[3]}"
            w.writerow([flow_s, seq, first["frame"], f"{first['ts']:.9f}", first["end"], later["frame"], f"{later['ts']:.9f}", f"{ack_ts:.9f}"])


def write_csv_mapped(out_csv, mapped):
    with open(out_csv, "w", newline="") as f:
        w = csv.writer(f)
        hdr = ["flow", "seq", "l4_first_frame", "l4_first_ts", "l4_later_frame", "l4_later_ts", "ack_ts", "air_first_frame", "air_first_ts", "air_first_wlan", "air_first_rad", "air_later_frame", "air_later_ts", "air_later_wlan", "air_later_rad", "match_dt_first_s", "match_dt_later_s"]
        w.writerow(hdr)
        for m in mapped:
            flow = m["flow"]
            flow_s = f"{flow[0]}:{flow[2]} -> {flow[1]}:{flow[3]}"
            w.writerow([
                flow_s,
                m["seq"],
                m["l4_first_frame"], f"{m['l4_first_ts']:.9f}",
                m["l4_later_frame"], f"{m['l4_later_ts']:.9f}",
                f"{m['ack_ts']:.9f}",
                m["air_first_frame"], f"{m['air_first_ts']:.9f}" if m["air_first_ts"] else "", int(m["air_first_wlan"]) if m["air_first_wlan"] is not None else "", m["air_first_rad"] if m["air_first_rad"] is not None else "",
                m["air_later_frame"], f"{m['air_later_ts']:.9f}" if m["air_later_ts"] else "", int(m["air_later_wlan"]) if m["air_later_wlan"] is not None else "", m["air_later_rad"] if m["air_later_rad"] is not None else "",
                f"{m['match_dt_first']:.6f}" if m["match_dt_first"] is not None else "",
                f"{m['match_dt_later']:.6f}" if m["match_dt_later"] is not None else "",
            ])


def summarize(mapped):
    total = len(mapped)
    mapped_count = sum(1 for m in mapped if m["air_first_frame"] is not None or m["air_later_frame"] is not None)
    # wireless retry if either air_first or air_later has wlan True or rad>0
    wireless = 0
    for m in mapped:
        f = False
        if m["air_first_wlan"]:
            f = True
        if m["air_first_rad"] is not None and m["air_first_rad"] > 0:
            f = True
        if m["air_later_wlan"]:
            f = True
        if m["air_later_rad"] is not None and m["air_later_rad"] > 0:
            f = True
        if f:
            wireless += 1
    print(f"Total pairs (first-acked rule) in L4: {total}")
    print(f"Pairs with at least one mapping in air: {mapped_count} ({(mapped_count/total*100) if total else 0:.1f}%)")
    print(f"Pairs with wireless retry (wlan.fc.retry or radiotap.data_retries>0): {wireless} ({(wireless/total*100) if total else 0:.1f}%)")


def main():
    if len(sys.argv) < 3:
        print("Usage: first_ack_map_air.py <l4.pcap> <air.pcap> [time_tolerance_ms]")
        sys.exit(1)
    l4 = Path(sys.argv[1])
    air = Path(sys.argv[2])
    tol_ms = float(sys.argv[3]) if len(sys.argv) >= 4 else 100.0
    tol_s = tol_ms / 1000.0

    data_pkts, ack_idx = extract_l4(l4)
    pairs = find_first_ack_pairs(data_pkts, ack_idx)
    out_pairs = l4.with_name(l4.stem + "_firstacked_pairs.csv")
    write_csv_pairs(out_pairs, pairs)
    air_index = extract_air_index(air)
    mapped = map_to_air(pairs, air_index, tol_s=tol_s)
    out_mapped = l4.with_name(l4.stem + f"_firstacked_mapped_to_{air.stem}_annotated.csv")
    write_csv_mapped(out_mapped, mapped)
    summarize(mapped)
    print(f"Wrote pairs CSV: {out_pairs}")
    print(f"Wrote mapped annotated CSV: {out_mapped}")


if __name__ == '__main__':
    main()
