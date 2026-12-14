## cozy-stack search rebuild

Delete the search indices, create them again from the config, and reset the instances

### Synopsis


cozy-stack search rebuild deletes the search indices and creates them again,
for example after a change of search.opensearch.shards. Then it resets the
instances that have the search trigger: the search misses their files until
their indexing job has run.

The indices take the settings that the stack behind the admin API loaded at
startup: restart every stack with the new config first.


```
cozy-stack search rebuild [flags]
```

### Examples

```
$ cozy-stack search rebuild
```

### Options

```
      --force   Rebuild without asking for confirmation
  -h, --help    help for rebuild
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

