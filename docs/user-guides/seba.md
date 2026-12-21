# Seba — Infrastructure & Hardware

Seba maps your infrastructure: hardware capabilities, architecture topology, fleet discovery, and project registry. Absorbs the former Hapi (hardware) and Khepri (fleet) modules.

## Commands

### Hardware summary
```bash
sirsi seba hardware           # Dashboard: CPU, GPU, RAM, ANE, accelerators
sirsi seba hardware --json    # Full hardware profile as JSON
```

Detects: CPU model/cores, total RAM, GPU (name + Metal family), Neural Engine, CUDA, ROCm, accelerator routing.

### Deep system profile
```bash
sirsi seba profile            # Save full profile to ~/.config/pantheon/profile.json
sirsi seba profile --json     # Also print to stdout
```

Writes hardware + accelerator data as JSON for consumption by other tools.

### ML tokenization
```bash
sirsi seba compute --tokenize "Hello world"   # Tokenize via ANE or CPU
sirsi seba compute --tokenize "text" --json    # JSON with latency measurement
```

Routes to the fastest available accelerator (ANE > Metal > CPU).

### Architecture mapping
```bash
sirsi seba scan               # Build infrastructure graph
sirsi seba scan --format html # Render as interactive HTML
sirsi seba scan --json        # Export graph as JSON
```

Populates a graph with hardware nodes, running containers, and system topology.

### Architectural diagrams
```bash
sirsi seba diagram --type hierarchy         # Deity hierarchy
sirsi seba diagram --type dataflow          # CLI data flow
sirsi seba diagram --type modules           # Go import graph
sirsi seba diagram --type all               # All diagrams
sirsi seba diagram --type all --html        # Local HTML diagram page
```

Generates Mermaid diagrams. With `--html`, writes `.pantheon/diagrams.html` locally;
the page uses bundled Mermaid and system fonts instead of fetching scripts or
fonts. Its content security policy blocks external resource connections. Some
diagrams contain local machine details, so review the output before sharing it.
The command does not write to the project's public `docs` tree. The separate
checked-in historical `docs/seba.html` page can still load external resources.

On macOS, the renderer secures an empty staging directory before creating the
output file, removes inherited ACLs, and requests POSIX mode 0600 before writing.
It stops before writing if any step fails or the secured staging directory
contains an entry. A user who opened that directory before ACL removal may still
list it and see the temporary filename. The secured file denies that user read
and write access. The output directory and its ancestors must be
trusted. A successful rewrite replaces the output as a new file, without
preserving links or ACLs from the old file. Windows access depends on inherited
ACLs, which this command does not qualify. Old copies and already-open files
keep their existing permissions. Bundled third-party code can still read the
page contents; the offline policy is not a complete sandbox for hostile data.

### Project registry
```bash
sirsi seba book               # List git repos in current directory
```

Enumerates git repositories and shows the last commit for each.

### Fleet discovery
```bash
sirsi seba fleet                          # Discover network hosts
sirsi seba fleet --containers             # Docker-only audit
sirsi seba fleet --confirm-network        # Active network scan (requires opt-in)
sirsi seba fleet --subnet 192.168.1.0/24  # Scan specific subnet
```

Network scanning requires explicit `--confirm-network` flag. Docker audit works without it.

## Platform Support

| Feature | macOS | Linux | Windows |
|---------|-------|-------|---------|
| Hardware detection | Full (ANE, Metal) | Full (CUDA, ROCm) | Partial |
| Architecture mapping | Full | Full | Partial |
| Fleet discovery | Full | Full | Not supported |
| Diagrams | Full | Full | Full |

Third-party notices appear in the generated viewer and can also be printed with
`sirsi seba diagram --licenses`.
