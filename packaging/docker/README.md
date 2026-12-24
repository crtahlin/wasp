# Docker compose

The docker-compose provides an app container for Bee.
To prepare your machine to run docker compose execute

```bash
mkdir -p bee && cd bee
wget -q https://raw.githubusercontent.com/crtahlin/wasp/main/packaging/docker/docker-compose.yml
wget -q https://raw.githubusercontent.com/crtahlin/wasp/main/packaging/docker/env -O .env
```

Set all configuration variables inside `.env`

If you want to run node in full mode, set `BEE_FULL_NODE=true`

Bee requires an Ethereum endpoint to function. Obtain a free Infura account and set:

- `BEE_BLOCKCHAIN_RPC_ENDPOINT=wss://sepolia.infura.io/ws/v3/xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx`

Set bee password by either setting `BEE_PASSWORD` or `BEE_PASSWORD_FILE`

If you want to use password file set it to

- `BEE_PASSWORD_FILE=/password`

Mount password file local file system by adding

```yaml
- ./password:/password
```

to bee volumes inside `docker-compose.yml`

Start it with

```bash
docker-compose up -d
```

From logs find URL line with `on sepolia you can get both sepolia eth and sepolia bzz from` and prefund your node

```bash
docker-compose logs -f bee-1
```

Update services with

```bash
docker-compose pull && docker-compose up -d
```

## Stopping a staked node

A stop waits for a pending storage-lottery reveal (`stop-wait-for-reveal`):
about 200 s at 5-second blocks when the reveal is mined early, and up to
415 s, calculated from the code, right after a commit. The compose file
sets `stop_grace_period: 10m` so Docker does not kill the container first;
a copied service needs the same line. On a network with 12-second blocks
(Sepolia) use `20m`. On Kubernetes, set `terminationGracePeriodSeconds: 600`
on the pod (1200 on 12-second blocks): the default of 30 s cuts the stop
short.

A kill before the store has closed costs a full recovery at the next
start, hours on a large reserve, and a kill during the wait loses the
reveal, which freezes the stake for about 9 days. Do not use `docker kill`
or a shorter `docker stop -t`. See
[stopping a node](../../docs/operators/stopping-a-node.md).

The compose file runs `ghcr.io/crtahlin/wasp` at a release tag. Change the
tag to the release you want; there is no `stable` tag.

## Running multiple Bee nodes

It is easy to run multiple bee nodes with docker compose by adding more services to `docker-compose.yaml`
To do so, open `docker-compose.yaml`, copy lines 4-54 and past this after line 54 (whole bee-1 section).
In the copied lines, replace all occurrences of `bee-1` with `bee-2` and adjust the `API_ADDR` and `P2P_ADDR` to respectively `1733`, `1734.`
Lastly, add your newly configured services under `volumes` (last lines), such that it looks like:

```yaml
volumes:
  bee-1:
  bee-2:
```

If you want to create more than two nodes, simply repeat the process above, ensuring that you keep unique name for your bee services and update the ports
