# Several servers

One server is enough until its line is full. After that you can add **edge servers**. Encoders still
connect only to the main server. The edges fetch a stream when the first listener asks for it, and pass it on.

```
encoder ──► main server ──► edge 1 ──► listeners
            panel, data  └─► edge 2 ──► listeners
```

The live stream of [video stations](video.md#several-servers) takes the same way. Below, *listeners* means their viewers, too.

Listeners keep the address they know. The main server sends each one to the edge with the fewest
listeners. HLS players and the ready-made web player also learn the addresses of other servers and move there
by themselves when their server fails.

## Add an edge

On the new server you need Docker, a domain that points to it, for example `edge1.example.com`, and these ports:

| Port | Open for |
|---|---|
| 80, 443, 8000 | everyone |
| 8444 | the main server only |

On the main server open port 8444 for the edge servers only.

1. Unpack the **same version** of the software on the new server and run

   ```sh
   ./install.sh edge
   ```

   It asks for a short name such as `edge1` and for the address at which the main server reaches it, for
   example `edge1.example.com:8444`. A private address between the servers works as well.
2. It shows a join code that starts with `rsbs1.` The code contains a password. Do not send it by e-mail.
3. In the panel open **Servers**. The first time, edit the main server and enter the address at which the edges
   reach it, such as `stream.example.com:8444`.
4. **Add server**: paste the join code and enter the public address `https://edge1.example.com`.

The edge then gets its own certificate from Let's Encrypt and takes listeners. There is nothing else to set
up on it: stations, limits and blocked addresses come from the main server.

The servers talk to each other encrypted, and each one accepts only the certificate that it learned from the join code.

## Day to day

- **Pause** a server before maintenance. It gets no new listeners; those it has stay until they leave.
- **Remove** it when no listeners are left. Otherwise its newest statistics and 5651 records can be lost;
  the panel warns about it.
- **Update** the main server first, then the edges one after the other: pause, wait, unpack the new version,
  `./install.sh edge`, resume.
- By default the main server serves listeners itself only when no edge works. You can change that when you edit
  the main server.

## What to expect

Measured with containers on one computer: when an edge server was killed, the web player was silent for at
most 0.3 seconds with the Icecast stream and did not stop with HLS. When an edge server hung, that is, kept its
connections open without sending, it took about 5 seconds with Icecast and 4 with HLS. When no edge was left at all, HLS needed
about 4 seconds to continue on the main server.

Know the limits:

- **The main server is needed.** Encoders are connected to it. If it fails, everything stops. The edges reconnect
  by themselves when it is back.
- The main server only needs a line for the encoders, the edges and the panel, not for all listeners.
- A player that does not follow redirects cannot use the edges with the plain stream address. Nearly all
  players do. For the others, let the main server take listeners.
- Players other than the ready-made web player and HLS players reconnect only if they are built to do so.
- Limits for listeners per station apply to all servers together, but the servers exchange numbers once
  a second. For a moment there can be a few listeners too many.
- The country databases are passed on to the edges by the main server.
- Full IP addresses are recorded by the server that the listener uses and are collected by the main server.
  Take this into account when an edge is in another country.
