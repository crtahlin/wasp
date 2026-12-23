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
//   compare-bin ART FULL CODE print whether the artifact's creation bytecode
//                             has the sha256 FULL of the ABI module v0.9.5
//                             bin, and whether it does without its CBOR
//                             metadata trailer (sha256 CODE); both hash the
//                             0x-prefixed lowercase hex string
//   deploy-second URL ART DEPLOYED
//                             deploy the v0.9.5 Redistribution of ART with the
//                             staking, postage stamp and price oracle of
//                             DEPLOYED, grant it PRICE_UPDATER_ROLE on the
//                             oracle and REDISTRIBUTOR_ROLE on staking and the
//                             postage stamp, set its sample maximum as the
//                             harness does for the first contract, read every
//                             role back, and add it to DEPLOYED as
//                             redistribution_v095 (wasp #1001)
//   burn-gas FILE REVEAL CLAIM
//                             make reveal() and claim() of the Redistribution
//                             source FILE write REVEAL and CLAIM storage slots
//                             that were zero, fresh ones on every call, so
//                             that each uses a known larger amount of gas
//                             (wasp #910); the contract's ABI does not change
//   export-set ART ORIG OUT   the second contract set (wasp #1028): write the
//                             abi and creation bytecode of Redistribution,
//                             PriceOracle, StakeRegistry and PostageStamp of
//                             the build ART to OUT/<name>.json, and print
//                             whether all but Redistribution have the
//                             deployed bytecode of the image's build ORIG
'use strict';
const fs = require('fs');
const path = require('path');

const [cmd, a1, a2, a3] = process.argv.slice(2);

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

function compareBin(art, wantFull, wantCode) {
  const crypto = require('crypto');
  const sha = (x) => crypto.createHash('sha256').update(x).digest('hex');
  const b = JSON.parse(fs.readFileSync(art, 'utf8')).bytecode.toLowerCase();
  // the creation code without its CBOR metadata trailer, whose last two
  // bytes give its length: the metadata hashes the compiler input (source
  // paths, settings), not the code
  const n = parseInt(b.slice(-4), 16);
  const code = b.slice(0, b.length - 2 * (n + 2));
  console.log('same_bytecode_as_abi_module_Redistribution_v095 ' + (sha(b) === wantFull));
  console.log('same_code_as_abi_module_Redistribution_v095 ' + (sha(code) === wantCode));
}

// contractAddr finds a contract of the first deploy by a name pattern.
function contractAddr(d, re) {
  const k = Object.keys(d.contracts).find((n) => re.test(n));
  if (!k) throw new Error('no contract matching ' + re + ' in deployed.json');
  return d.contracts[k].address;
}

async function deploySecond(url, art, deployedFile) {
  const { ethers } = require('/app/node_modules/ethers');
  const p = new ethers.providers.JsonRpcProvider(url);
  // the deployer, the contracts' admin, through anvil's impersonation: the
  // test keys were removed before the first deploy
  const deployer = fs.readFileSync('/out/deployer.txt', 'utf8').trim();
  await p.send('anvil_impersonateAccount', [deployer]);
  const admin = p.getSigner(deployer);
  const a = JSON.parse(fs.readFileSync(art, 'utf8'));
  const d = JSON.parse(fs.readFileSync(deployedFile, 'utf8'));
  const staking = contractAddr(d, /^staking$|stake/i);
  const postage = contractAddr(d, /^postageStamp$|postage/i);
  const oracle = contractAddr(d, /oracle/i);
  const c = await new ethers.ContractFactory(a.abi, a.bytecode, admin).deploy(staking, postage, oracle);
  const receipt = await c.deployTransaction.wait();
  const roleAbi = [
    'function grantRole(bytes32 role, address account)',
    'function hasRole(bytes32 role, address account) view returns (bool)',
  ];
  const grants = [
    [oracle, ethers.utils.id('PRICE_UPDATER_ROLE')],
    [staking, ethers.utils.id('REDISTRIBUTOR_ROLE')],
    [postage, ethers.utils.id('REDISTRIBUTOR_ROLE')],
  ];
  for (const [target, role] of grants) {
    const t = new ethers.Contract(target, roleAbi, admin);
    await (await t.grantRole(role, c.address)).wait();
    if (!(await t.hasRole(role, c.address))) throw new Error('role ' + role + ' on ' + target + ' not granted');
  }
  await (await c.setSampleMaxValue(ethers.constants.MaxUint256)).wait();
  await p.send('anvil_stopImpersonatingAccount', [deployer]);
  d.contracts.redistribution_v095 = { address: c.address, block: receipt.blockNumber };
  fs.writeFileSync(deployedFile, JSON.stringify(d, null, 2) + '\n');
  console.log('redistribution_v095 ' + c.address + ' block ' + receipt.blockNumber);
}

// The three lines burnGas edits; each must occur exactly once.
const BURN_ANCHORS = {
  state: '    // Maximum value of the keccack256 hash.',
  reveal: '    function reveal(uint8 _depth, bytes32 _hash, bytes32 _revealNonce) external whenNotPaused {',
  claim: '        winnerSelection();',
};

// The contracts of the second set (wasp #1028), by artifact path under
// artifacts/src.
const SET_CONTRACTS = {
  Redistribution: 'Redistribution.sol/Redistribution.json',
  PriceOracle: 'PriceOracle.sol/PriceOracle.json',
  StakeRegistry: 'Staking.sol/StakeRegistry.json',
  PostageStamp: 'PostageStamp.sol/PostageStamp.json',
};

// exportSet writes the abi and creation bytecode of each set contract of
// the build in artDir to outDir/<name>.json, and prints, for every one but
// Redistribution, whether its deployed bytecode equals the image's in
// origDir.
function exportSet(artDir, origDir, outDir) {
  fs.mkdirSync(outDir, { recursive: true });
  for (const [name, rel] of Object.entries(SET_CONTRACTS)) {
    const a = JSON.parse(fs.readFileSync(path.join(artDir, 'src', rel), 'utf8'));
    if (!/^0x[0-9a-fA-F]+$/.test(a.bytecode || '')) throw new Error('export-set: no bytecode for ' + name);
    fs.writeFileSync(path.join(outDir, name + '.json'), JSON.stringify({ abi: a.abi, bytecode: a.bytecode }) + '\n');
    if (name === 'Redistribution') continue;
    const b = JSON.parse(fs.readFileSync(path.join(origDir, 'src', rel), 'utf8'));
    console.log('set_same_bytecode_as_image_' + name + ' ' + (a.deployedBytecode === b.deployedBytecode));
  }
}

function burnLoop(n) {
  return ' for (uint256 gasBurnI = 0; gasBurnI < ' + n + '; gasBurnI++) { gasBurnSlots[++gasBurnNext] = 1; }';
}

function burnGas(file, reveal, claim) {
  for (const v of [reveal, claim]) {
    if (!/^[0-9]+$/.test(v || '') || Number(v) > 1000) {
      throw new Error('burn-gas: slot counts must be numbers from 0 to 1000, got ' + v);
    }
  }
  let c = fs.readFileSync(file, 'utf8');
  const edits = {
    state: '    mapping(uint256 => uint256) private gasBurnSlots; uint256 private gasBurnNext;' + BURN_ANCHORS.state.slice(3),
    reveal: BURN_ANCHORS.reveal + burnLoop(reveal),
    claim: BURN_ANCHORS.claim + burnLoop(claim),
  };
  for (const k of Object.keys(BURN_ANCHORS)) {
    const n = c.split(BURN_ANCHORS[k]).length - 1;
    if (n !== 1) throw new Error('burn-gas: expected one ' + k + ' line in ' + file + ', found ' + n);
    c = c.replace(BURN_ANCHORS[k], edits[k]);
  }
  fs.writeFileSync(file, c);
  console.log('gas_burn_slots reveal ' + reveal + ' claim ' + claim);
}

(async () => {
  switch (cmd) {
    case 'burn-gas': return burnGas(a1, a2, a3);
    case 'patch-config': return patchConfig(a1);
    case 'compare-bytecode': return compareBytecode(a1, a2);
    case 'fund': return fund(a1);
    case 'summarise': return summarise(a1);
    case 'compare-bin': return compareBin(a1, a2, a3);
    case 'deploy-second': return deploySecond(a1, a2, a3);
    case 'export-set': return exportSet(a1, a2, a3);
    default: throw new Error('unknown command ' + cmd);
  }
})().catch((e) => {
  console.error(e.message || e);
  process.exit(1);
});
