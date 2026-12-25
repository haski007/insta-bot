"""Outbound-network guard shared by pytest and the bench server subprocess.

Any socket connect / DNS lookup that is not loopback is recorded in BLOCKED and
raises. Service code swallows broad exceptions, so tests must also assert that
BLOCKED stayed empty (conftest does this after every test).
"""
import ipaddress
import socket

BLOCKED: list[str] = []
_installed = False


def _is_loopback(host) -> bool:
    if host is None:
        return True
    if isinstance(host, bytes):
        host = host.decode("ascii", "replace")
    if host in ("localhost", ""):
        return True
    try:
        return ipaddress.ip_address(host.split("%")[0]).is_loopback
    except ValueError:
        return False


def install() -> None:
    global _installed
    if _installed:
        return
    _installed = True
    real_connect = socket.socket.connect
    real_connect_ex = socket.socket.connect_ex
    real_getaddrinfo = socket.getaddrinfo

    def _check(address, what):
        if isinstance(address, tuple) and not _is_loopback(address[0]):
            BLOCKED.append(f"{what} {address[0]}:{address[1]}")
            raise RuntimeError(f"network blocked by test guard: {what} {address!r}")

    def connect(self, address):
        _check(address, "connect")
        return real_connect(self, address)

    def connect_ex(self, address):
        _check(address, "connect_ex")
        return real_connect_ex(self, address)

    def getaddrinfo(host, *args, **kwargs):
        if not _is_loopback(host):
            BLOCKED.append(f"getaddrinfo {host}")
            raise RuntimeError(f"network blocked by test guard: getaddrinfo {host!r}")
        return real_getaddrinfo(host, *args, **kwargs)

    socket.socket.connect = connect
    socket.socket.connect_ex = connect_ex
    socket.getaddrinfo = getaddrinfo
