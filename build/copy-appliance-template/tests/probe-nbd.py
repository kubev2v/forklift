import sys
import time

import nbd

port, expected, *certs = sys.argv[1:]
for attempt in range(20):
    h = nbd.NBD()
    if certs:
        h.set_tls(nbd.TLS_REQUIRE)
        h.set_tls_certificates(certs[0])
        h.set_tls_verify_peer(True)
    else:
        h.set_tls(nbd.TLS_DISABLE)
    # Send the write to the server even when it advertises a read-only export.
    h.set_strict_mode(h.get_strict_mode() & ~nbd.STRICT_COMMANDS)
    try:
        h.connect_tcp('127.0.0.1', port)
        sector = h.pread(512, 0)
        break
    except nbd.Error:
        if expected == 'deny':
            sys.exit(0)
        if attempt == 19:
            raise
        time.sleep(.1)

if expected == 'deny':
    sys.exit('unauthorized client read from TLS-required export')
if sector != b'forklift-nbd-smoke\n'.ljust(512, b'\0'):
    sys.exit('wrong test disk')
try:
    h.pwrite(sector, 0)
except nbd.Error as e:
    if e.errno != 'EPERM':
        raise
else:
    sys.exit('server accepted a write')
h.shutdown()
