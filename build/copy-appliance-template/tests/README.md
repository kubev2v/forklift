# Check the template's NBD payload

To verify that the baked `nbdkit` launcher can load the file plugin, read a
file from a disposable clone. From a workstation, forward a loopback port to
the server on the clone:

```sh
ssh -t -L 127.0.0.1:21089:127.0.0.1:21089 root@clone \
  /usr/local/bin/nbdkit -f -r -i 127.0.0.1 -p 21089 --tls=off file /etc/os-release
```

In a second terminal, `nbdcopy nbd://127.0.0.1:21089 -` should print the
clone's `/etc/os-release`. Stop the server with Ctrl-C.
