# Omni Infrastructure Provider for DigitalOcean

> :warning: This is **not** an official Sidero Labs provider. It is an
> independent, community-maintained project and is not affiliated with,
> endorsed by, or supported by Sidero Labs. :warning:

Can be used to automatically provision Talos nodes as droplets in a
DigitalOcean account.

## Requirements

- A DigitalOcean account and a personal access token with read/write scope
- An Omni account and an infrastructure provider key
- Network connectivity between the infrastructure provider and the
  DigitalOcean API (`api.digitalocean.com`)
- At least one SSH key uploaded to your DigitalOcean account (DO requires it
  on droplet create; Talos itself does not honor SSH)

## Running Infrastructure Provider

Create the configuration file for the provider:

```yaml
digitalocean:
  token: dop_v1_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx
```

The token can also be supplied via the `DIGITALOCEAN_TOKEN` environment
variable, which takes precedence over the file.

### Using Docker

> **Note:** The `--omni-service-account-key` flag expects an *infra provider
> key*, not an Omni service account key. Make sure to provide the correct
> key type.

Build the image (no published image yet) and run it:

```bash
docker build -t omni-infra-provider-digitalocean:dev .

docker run -it -d \
  -v ./config.yaml:/config.yaml \
  omni-infra-provider-digitalocean:dev \
  --config-file /config.yaml \
  --omni-api-endpoint https://<account-name>.omni.siderolabs.io/ \
  --omni-service-account-key <infra-provider-key>
```

### Example Docker Compose

A `docker-compose.yml` is included that builds from source and reads
credentials from `.env`:

```yaml
services:
  provider:
    build:
      context: .
      target: image-omni-infra-provider-digitalocean
    image: omni-infra-provider-digitalocean:dev
    restart: unless-stopped
    environment:
      DIGITALOCEAN_TOKEN: ${DIGITALOCEAN_TOKEN}
      OMNI_ENDPOINT: ${OMNI_ENDPOINT}
      OMNI_SERVICE_ACCOUNT_KEY: ${OMNI_SERVICE_ACCOUNT_KEY}
```

Set up `.env` and start the provider with the supplied Makefile shortcuts:

```bash
cp .env.example .env
$EDITOR .env       # fill in DIGITALOCEAN_TOKEN, OMNI_ENDPOINT, OMNI_SERVICE_ACCOUNT_KEY

make up            # rebuild image (no cache) + recreate container
make logs          # docker compose logs -f
make down          # stop + remove
```

## Creating a Machine Class for Auto Provision

To enable automatic provisioning of Talos nodes, define a machine class in
Omni that targets this provider via its ID (`digitalocean`) and supplies the
DigitalOcean-specific fields under `providerData`.

Example machine class definition:

```yaml
metadata:
  name: do-ams3-small
spec:
  matchLabels: {}
  infraProviderID: digitalocean
  providerData: |
    region: ams3
    size: s-2vcpu-4gb
    ssh_keys:
      - name: my-laptop
    tags:
      - environment=dev
    additional_volumes:
      - size: 100
        type: xfs
    private_networking: true
```

Apply the machine class with the Omni UI or CLI.

### `providerData` fields

| Field | Type | Required | Notes |
| --- | --- | --- | --- |
| `region` | string | yes | DigitalOcean region slug (`ams3`, `nyc1`, …) |
| `size` | string | yes | Droplet size slug (`s-2vcpu-4gb`, …) |
| `ssh_keys` | []object | yes | List of `{ name }` entries. Each `name` must match an SSH key already uploaded to your DigitalOcean account |
| `vpc_uuid` | string | no | Attach to a specific VPC |
| `tags` | []string | no | Extra DO tags applied to the droplet (the provider always adds the `omni-managed` tag) |
| `additional_volumes` | []object | no | Block-storage volumes created per droplet, attached at create time and deleted on deprovision. Each entry: `size` (GB, required), `type` (`ext4` or `xfs`, default `ext4`), optional `name` (defaults to `<droplet_name>-vol<index>`). Data is **not** preserved across machine replacement |
| `ipv6` | bool | no | Enable IPv6 |
| `monitoring` | bool | no | Enable DO monitoring |
| `backups` | bool | no | Enable DO backups |
| `private_networking` | bool | no | Enable private networking |

See [`test/machineclass.yaml`](test/machineclass.yaml) for a complete example.

### Looking up valid values

All of these come from your DigitalOcean account.
Use [`doctl`](https://docs.digitalocean.com/reference/doctl/) or `curl`:

| Field | `doctl` | API |
| --- | --- | --- |
| `region` | `doctl compute region list` | `GET /v2/regions` |
| `size` | `doctl compute size list` | `GET /v2/sizes` |
| `vpc_uuid` | `doctl vpcs list` | `GET /v2/vpcs` |
| `ssh_keys` | `doctl compute ssh-key list` | `GET /v2/account/keys` |

```sh
# raw API
curl -H "Authorization: Bearer $DIGITALOCEAN_TOKEN" https://api.digitalocean.com/v2/sizes
```

### Scaling a Cluster with the Machine Class

You can now use the `do-ams3-small` machine class above to scale an
existing cluster up or down, or to create a new cluster:

- **To scale up:** Increase the desired number of machines in your cluster
  configuration. Omni will automatically provision new droplets using the
  specified machine class.
- **To scale down:** Decrease the desired number of machines. Omni will
  remove excess droplets accordingly.
- **To create a new cluster:** Specify the machine class in your cluster
  manifest when creating a new cluster.

Example cluster manifest snippet:

```yaml
spec:
  machineClass: do-ams3-small
  replicas: 3
```

## Using Executable

Build the project (requires Go and `protoc`):

```bash
make build
```

Run the executable:

```bash
DIGITALOCEAN_TOKEN=dop_v1_... \
  ./_out/omni-infra-provider-digitalocean \
    --omni-api-endpoint https://<account-name>.omni.siderolabs.io/ \
    --omni-service-account-key <infra-provider-key>
```

## License

[MPL-2.0](LICENSE)
