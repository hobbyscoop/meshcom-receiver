These are synthetic, offline-only fixtures, not received radio transmissions.

Generated with dxlAPRS `loratx` at revision
`a291ac481b86097735108525765edc528e97a23f`, then decoded with the deployed
`ghcr.io/hobbyscoop/lorarx:a291ac4` binary in a container without network access
(only its own loopback UDP socket was used for JSON output).

Settings: unsigned 8-bit IQ, 2.4 MS/s, +475000 Hz offset, 250 kHz bandwidth,
SF11, CR 4/6, sync 0x2b, explicit header, normal IQ, CRC on, automatic LDRO off.
`p8` and `p32` test 8- and 32-symbol preambles. In each case the complete
decoded payload matched the generated MeshCom frame byte for byte, with valid
LoRa CRC and MeshCom FCS. No fixture was sent to an iGate or radio transmitter.
