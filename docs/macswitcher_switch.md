## macswitcher switch

Switch the active network context

### Synopsis

Switch the active network context.

A context whose dns.reset_to_dhcp is true hands DNS back to DHCP before
anything else happens, then uses whatever DNS servers DHCP offers as this
switch's upstream forwarders - see docs/macswitcher_config.md.

```
macswitcher switch CONTEXT [flags]
```

### Options

```
  -h, --help[=true|false]   help for switch
```

### Options inherited from parent commands

```
      --config string   global config file (default: ~/.config/macswitcher/config.yaml)
```

### SEE ALSO

* [macswitcher](macswitcher.md)	 - Manage macOS network contexts, DNS, and proxy services

