// Helpers for deploy-inner.sh; run with the image's node and its ethers v5.
// Test tooling for the local test chain, see
// docs/agent-playbooks/local-test-chain.md.
//
//   patch-config URL          point the `localhost` network at URL and sign
//                             with the test accounts of the `hardhat` network
//                             (their keys go to /tmp/keys.json only)
//   compare-bytecode NEW OLD  for Redistribution and PriceOracle, print
//                             whether the deployed bytecode equals the image's
//   fund URL                  anvil_setBalance 10,000 ETH on every test
//                             account; prints the deployer address
//   summarise FILE            addresses and deploy blocks from the deploy's
//                             localhost_deployed.json
'use strict';
const fs = require('fs');
const path = require('path');

const [cmd, a1, a2] = process.argv.slice(2);

function patchConfig(url) {
  const file = '/app/hardhat.config.ts';
  let c = fs.readFileSync(file, 'utf8');
  const keys = [...c.matchAll(/privateKey: '(0x)?([0-9a-fA-F]{64})'/g)].map((m) => '0x' + m[2]);
  if (keys.length < 6) throw new Error('found ' + keys.length + ' test accounts');
  const re = /localhost: \{\n(\s*)url: 'http:\/\/localhost:8545',/;
  if (!re.test(c)) throw new Error('localhost network not found in hardhat.config.ts');
  c = c.replace(re, (m, sp) => 'localhost: {\n' + sp + 'url: ' + JSON.stringify(url) + ', accounts: ' + JSON.stringify(keys) + ',');
  fs.writeFileSync(file, c);
  fs.writeFileSync('/tmp/keys.json', JSON.stringify(keys), { mode: 0o600 });
}

function compareBytecode(newDir, oldDir) {
  for (const c of ['Redistribution', 'PriceOracle']) {
    const rel = path.join('src', c + '.sol', c + '.json');
    const a = JSON.parse(fs.readFileSync(path.join(newDir, rel), 'utf8')).deployedBytecode;
    const b = JSON.parse(fs.readFileSync(path.join(oldDir, rel), 'utf8')).deployedBytecode;
    console.log('same_bytecode_as_image_' + c + ' ' + (a === b));
  }
}

async function fund(url) {
  const { ethers } = require('/app/node_modules/ethers');
  const p = new ethers.providers.JsonRpcProvider(url);
  const keys = JSON.parse(fs.readFileSync('/tmp/keys.json', 'utf8'));
  for (const k of keys) {
    await p.send('anvil_setBalance', [new ethers.Wallet(k).address, '0x21e19e0c9bab2400000']);
  }
  console.log(new ethers.Wallet(keys[0]).address);
}

function summarise(file) {
  const d = JSON.parse(fs.readFileSync(file, 'utf8'));
  const o = { chainId: d.chainId, swarmNetworkId: d.swarmNetworkId, contracts: {} };
  for (const [k, v] of Object.entries(d.contracts)) o.contracts[k] = { address: v.address, block: v.block };
  console.log(JSON.stringify(o, null, 2));
}

(async () => {
  switch (cmd) {
    case 'patch-config': return patchConfig(a1);
    case 'compare-bytecode': return compareBytecode(a1, a2);
    case 'fund': return fund(a1);
    case 'summarise': return summarise(a1);
    default: throw new Error('unknown command ' + cmd);
  }
})().catch((e) => {
  console.error(e.message || e);
  process.exit(1);
});
