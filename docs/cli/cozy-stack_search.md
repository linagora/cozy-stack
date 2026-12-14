## cozy-stack search

Manage the server-side file search of instances

```
cozy-stack search <command> [flags]
```

### Options

```
  -h, --help   help for search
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

* [cozy-stack](cozy-stack.md)	 - cozy-stack is the main command
* [cozy-stack search enable](cozy-stack_search_enable.md)	 - Turn the file search on for an instance, or all of them with --all
* [cozy-stack search rebuild](cozy-stack_search_rebuild.md)	 - Delete the search indices, create them again from the config, and reset the instances
* [cozy-stack search reset](cozy-stack_search_reset.md)	 - Index an instance again from the start
* [cozy-stack search status](cozy-stack_search_status.md)	 - Show if the search trigger exists, and the last change indexed

