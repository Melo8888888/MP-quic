# quic-post-cellular

A tiny client to POST data over QUIC, forcing the initial path to bind to a specific network interface (e.g., `wwan0`) or local IP without disabling Wi?Fi. It uses the same HTTP/2-over-QUIC RoundTripper as `quic-post`.

## Usage

- Bind by interface name (default: wwan0):

  quic-post-cellular -url https://<host>:<port>/demo/echo -seconds 30 -bind-iface wwan0 -m -v

- Bind by local IP (overrides iface):

  quic-post-cellular -url https://<host>:<port>/demo/echo -bind-ip 10.0.0.5 -m

- Enable observe-only Active Manager and monitor queue on wwan0:

   -url https://<host>:<port>/demo/echo -mpm -mpm-ifaces wwan0

Notes:
- The program sets environment variables understood by the library:
  - `QUIC_BIND_IFACE`/`QUIC_BIND_IP` to control the initial UDP socket binding.
  - `QUIC_ACTIVE_OBSERVE` and `QUIC_ACTIVE_QUEUE_IFACES` when `-mpm` is used.
- The initial QUIC handshake and first path will use the chosen binding. Multipath (if `-m` is true) may later add more paths (e.g., Wi?Fi) but the initial path is cellular.
