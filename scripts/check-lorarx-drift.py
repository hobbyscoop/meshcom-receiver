#!/usr/bin/env python3
"""Offline IQ regression. Requires built dxlAPRS loratx and Docker; never uploads."""
import argparse
import json
import pathlib
import subprocess
import tempfile

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--loratx", required=True, help="Path to native loratx executable")
parser.add_argument("--image", default="ghcr.io/hobbyscoop/lorarx:a291ac4")
args = parser.parse_args()
loratx = str(pathlib.Path(args.loratx).resolve())
frame = "3a78563412055045314c4f422d31323e3230343a4d657368436f6d206f66666c696e652053445220746573740009880dbd2909617e"
runner = r'''
import base64,json,pathlib,socket,subprocess
root=pathlib.Path('/data')
expected=bytes.fromhex((root/'frame.hex').read_text().strip())
totals={"0.02":0,"0.1":0}
for case in json.loads((root/'cases.json').read_text()):
    results={}
    for speed in totals:
        with socket.socket(socket.AF_INET,socket.SOCK_DGRAM) as sock:
            sock.bind(('127.0.0.1',0));sock.settimeout(0.1)
            command=['/usr/local/bin/lorarx','-i','/data/'+case['file'],
                     '-f','u8','-r','2400000','-o','475000','-b','8','-s','11',
                     '-X','2B','-a',speed,'-J','127.0.0.1:'+str(sock.getsockname()[1])]
            subprocess.run(command,check=True,capture_output=True,timeout=20)
            passed=False
            while True:
                try:
                    packet=json.loads(sock.recvfrom(65536)[0])
                    passed |= packet.get('crc')==1 and base64.b64decode(packet['payload'])==expected
                except socket.timeout:
                    break
            results[speed]=passed;totals[speed]+=passed
    print(json.dumps(dict(case,results=results)),flush=True)
print('Exact CRC-valid frames:',totals,flush=True)
assert totals['0.1']==9, 'candidate drift setting failed a clean IQ case'
'''
with tempfile.TemporaryDirectory(prefix="meshcom-drift-") as temporary:
    root = pathlib.Path(temporary)
    root.chmod(0o755)  # The decoder image runs as a non-root user.
    (root / "frame.hex").write_text(frame + "\n")
    cases = []
    for shift in (-4200, 0, 4200):
        for ppm in (-10, 0, 10):
            name = f"offset{shift}-clock{ppm}.iq"
            subprocess.run([
                loratx, "-i", str(root / "frame.hex"), "-H", "-C", "-c", "6",
                "-s", "11", "-b", "8", "-N", "2B", "-p", "8", "-r",
                str(2400000 * (1 + ppm / 1e6)), "-S", str(475000 + shift),
                "-f", "u8", "-g", "0.3", "-Z", "10", "-z", "10",
                "-o", str(root / name),
            ], check=True, timeout=20)
            cases.append(dict(file=name, offset_hz=shift, sample_clock_ppm=ppm))
    (root / "cases.json").write_text(json.dumps(cases))
    (root / "check.py").write_text(runner)
    subprocess.run([
        "docker", "run", "--rm", "--network", "none", "--read-only",
        "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
        "-v", str(root) + ":/data:ro", "--entrypoint", "python3", args.image,
        "/data/check.py",
    ], check=True, timeout=180)
