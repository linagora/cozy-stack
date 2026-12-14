## cozy-stack instances clean-oauth-clients

Delete OAuth clients by software ID

```
cozy-stack instances clean-oauth-clients <software_id> [flags]
```

### Examples

```
  $ cozy-stack instances clean-oauth-clients twake-admin-panel --dry-run
  $ cozy-stack instances clean-oauth-clients twake-admin-panel --domain cozy.localhost:8080 --dry-run
```

### Options

```
      --domain string   Specify the domain name of the instance
      --dry-run         Only report matching clients
  -h, --help            help for clean-oauth-clients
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

* [cozy-stack instances](cozy-stack_instances.md)	 - Manage instances of a stack

