# rittal-exporter

🔍 Optimized Prometheus exporter for Rittal CMC III based units (CMC, PDU, LCP).

The units expose their sensors through a generic SNMP table whose layout
differs per unit and attached sensor. Walking it on every scrape is slow, so
the exporter discovers the layout of each unit once and afterwards reads only
the current values, in two batched SNMP requests per scrape.

## Configuration

The exporter reads `config.yaml` from `/etc/rittal-exporter/` or the working
directory, or the file given with `--config.file`.

```yaml
community: "public"      # SNMPv2c community, used for all targets
targets:
  - host: "pdu-1.admin.example.edu"   # DNS name or IP address
    alias: "pdu-1"                    # optional second name for the target
    type: "pdu"                       # copied into the "type" label
```

| Flag                           | Default | Description                                                   |
|--------------------------------|---------|---------------------------------------------------------------|
| `--config.file`                |         | Path to the config file                                       |
| `--web.listen-address`         | `:9191` | Address to listen on                                          |
| `--discovery.refresh-interval` | `0`     | Rediscover the sensors of a unit periodically, e.g. `1h`      |
| `--version`                    |         | Print the version and exit                                    |

Without a refresh interval, sensors added to a unit show up after a restart of
the exporter. Units that are unreachable at startup are retried every minute.

## Usage

```sh
docker run -p 9191:9191 -v ./config.yaml:/etc/rittal-exporter/config.yaml:ro \
  ghcr.io/hm-edu/rittal-exporter
curl 'localhost:9191/metrics?target=pdu-1'
```

The exporter follows the
[multi-target exporter pattern](https://prometheus.io/docs/guides/multi-target-exporter/):
every request names the unit to scrape with the `target` parameter, which is
the `host` or `alias` of a configured target. Unknown targets yield `404`.
`/-/healthy` can be used for liveness probes.

```yaml
scrape_configs:
  - job_name: rittal
    scrape_interval: 1m
    scrape_timeout: 45s
    static_configs:
      - targets: [pdu-1]
    relabel_configs:
      - source_labels: [__address__]
        target_label: __param_target
      - source_labels: [__param_target]
        target_label: instance
      - target_label: __address__
        replacement: rittal-exporter:9191
```

## Metrics

| Metric                           | Labels                               | Description                                           |
|----------------------------------|--------------------------------------|-------------------------------------------------------|
| `rittal_value`                   | `device`, `variable`, `type`, `item` | Numeric reading, e.g. a temperature or power          |
| `rittal_status`                  | `device`, `variable`, `type`, `item` | Status code of a variable, e.g. `4` = OK, `5` = alarm |
| `rittal_up`                      |                                      | `1` if the scrape of the unit succeeded               |
| `rittal_scrape_duration_seconds` |                                      | Duration of the SNMP scrape                           |

`device` is the name of the (sub-)device as configured on the unit, `variable`
the name of the reading. `item` is set for readings that repeat per socket, fan
or sensor (`Socket 3`, `Fan1`, `In`, …) and empty otherwise. The full list of
status codes is part of the help text of `rittal_status`.

## Development

```sh
go test -race ./...
golangci-lint run
docker build -t rittal-exporter .
```

The tests run against an in-memory SNMP agent, no hardware is needed.
