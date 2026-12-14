## cozy-stack search status

Show if the search trigger exists, and the last change indexed

```
cozy-stack search status <domain> [flags]
```

### Examples

```
$ cozy-stack search status alice.cozy.localhost
```

### Options

```
  -h, --help   help for status
```

### Options inherited from parent commands

```
      --admin-host string   administration server host (default "localhost")
      --admin-port int      administration server port (default 6060)
  -c, --config string       configuration file (default "$HOME/.cozy.yaml")
      --host string         server host (default "localhost")
  -p, --port int            server port (default 8080)
```

### SEE ALSO

* [cozy-stack search](cozy-stack_search.md)	 - Manage the server-side file search of instances

