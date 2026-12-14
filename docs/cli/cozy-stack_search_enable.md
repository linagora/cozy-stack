## cozy-stack search enable

Turn the file search on for an instance, or all of them with --all

### Synopsis


cozy-stack search enable creates the search indices if needed, adds the trigger
that indexes the file changes of the instance, and pushes the first indexing
job, which indexes all the files of an instance that was never indexed.


```
cozy-stack search enable [domain] [flags]
```

### Examples

```
$ cozy-stack search enable alice.cozy.localhost
$ cozy-stack search enable --all
```

### Options

```
      --all    Enable search for all the instances
  -h, --help   help for enable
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

