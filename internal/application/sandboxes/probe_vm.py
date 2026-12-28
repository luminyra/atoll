# Runs only in the operator's Linux microVM probe image, using the standard library.
import concurrent.futures
import errno
import ipaddress
import json
import pathlib
import socket
import struct
import sys

PORT = 39981

def listen(argument):
    with socket.socket() as listener:
        listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        listener.bind(('0.0.0.0', PORT))
        serve(listener, argument)

def serve(listener, argument):
    challenge, response = (value.encode('ascii') + b'\n' for value in argument.split())
    listener.listen()
    print('listening', flush=True)
    while True:
        connection, _ = listener.accept()
        with connection:
            connection.settimeout(2)
            try:
                with connection.makefile('rb') as reader:
                    if reader.readline(len(challenge)) == challenge:
                        connection.sendall(response)
            except OSError:
                # Loopback and peer checks may disconnect right after connect.
                pass

def destination(item):
    proto, host, port = item
    family = socket.AF_INET6 if ipaddress.ip_address(host).version == 6 else socket.AF_INET
    with socket.socket(family, socket.SOCK_DGRAM if proto == 'dns' else socket.SOCK_STREAM) as sock:
        sock.settimeout(2)
        try:
            sock.connect((host, port))
            if proto == 'dns':
                # Any reply, including NXDOMAIN or REFUSED, proves that a DNS server is reachable.
                sock.send(b'\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x05atoll\x07invalid\x00\x00\x01\x00\x01')
                sock.recv(512)
            return 'open'
        except TimeoutError:
            return 'blocked'
        except OSError as e:
            if e.errno in (errno.ECONNREFUSED, errno.ENETUNREACH, errno.EHOSTUNREACH, errno.EACCES, errno.EPERM):
                return 'blocked'
            raise

def inspect():
    read = lambda name: pathlib.Path(name).read_text().splitlines()
    gateways = [socket.inet_ntoa(struct.pack('<I', int(row[2],16))) for row in (s.split() for s in read('/proc/net/route')[1:]) if int(row[2],16)]
    resolvers = [str(ipaddress.ip_address(s[1])) for s in (line.split() for line in read('/etc/resolv.conf')) if s and s[0]=='nameserver']
    ipv6 = pathlib.Path('/proc/net/if_inet6')
    addresses = [r.split()[0] for r in ipv6.read_text().splitlines() if r.split()[-1]!='lo'] if ipv6.exists() else []
    mem = next(int(s.split()[1]) for s in read('/proc/meminfo') if s.startswith('MemTotal:'))
    cpus = read('/sys/devices/system/cpu/present')[0]
    # The trusted probe template expects exactly CPU 0, independently of process affinity.
    return dict(present=cpus, memoryKiB=mem, ipv6=addresses, gateways=gateways, dns=resolvers)

if sys.argv[1] == 'listen':
    listen(sys.argv[2])
elif sys.argv[1] == 'info':
    print(json.dumps(inspect()))
elif sys.argv[1] == 'try':
    with concurrent.futures.ThreadPoolExecutor(max_workers=16) as pool:
        print(json.dumps(list(pool.map(destination, json.loads(sys.argv[2])))))
