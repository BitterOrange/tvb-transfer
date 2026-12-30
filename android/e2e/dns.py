"""DNS server for the emulator: relay.test is the host, nothing else exists.

This also keeps the emulator's own apps from reaching the internet.
"""
import socket

server = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
server.bind(("127.0.0.1", 53))
while True:
    try:
        query, client = server.recvfrom(512)
        labels, i = [], 12
        while query[i]:
            labels.append(query[i + 1 : i + 1 + query[i]].decode("latin1"))
            i += query[i] + 1
    except (IndexError, OSError):
        continue
    end = i + 5
    known = ".".join(labels).lower() == "relay.test"
    answer = known and query[i + 1 : i + 3] == b"\0\1"  # type A
    reply = query[:2] + (b"\x81\x80" if known else b"\x81\x83") + b"\0\1"
    reply += (b"\0\1" if answer else b"\0\0") + b"\0\0\0\0" + query[12:end]
    if answer:
        reply += b"\xc0\x0c\0\1\0\1\0\0\0\x3c\0\4" + socket.inet_aton("10.0.2.2")
    server.sendto(reply, client)
