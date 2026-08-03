/**
 * Browser wallet helpers for vAleditor — Keplr + Rabby (Cosmos).
 * Signing stays in the extension; vOps never sees the mnemonic.
 */
import {
  SigningStargateClient,
  calculateFee,
  GasPrice,
  type MsgEditValidatorEncodeObject,
} from '@cosmjs/stargate';
import type { OfflineSigner } from '@cosmjs/proto-signing';
import type { ValeditWalletParams } from '../api/types';

/** Cosmos SDK sentinel: leave description field unchanged. */
const DO_NOT_MODIFY = '[do-not-modify]';

export type WalletKind = 'keplr' | 'rabby';

declare global {
  interface Window {
    keplr?: KeplrLike;
    getOfflineSigner?: (chainId: string) => OfflineSigner;
    getOfflineSignerAuto?: (chainId: string) => Promise<OfflineSigner>;
    rabby?: unknown;
    ethereum?: { isRabby?: boolean };
  }
}

interface KeplrLike {
  enable: (chainId: string) => Promise<void>;
  experimentalSuggestChain: (chainInfo: Record<string, unknown>) => Promise<void>;
  getOfflineSigner: (chainId: string) => OfflineSigner;
  getOfflineSignerAuto?: (chainId: string) => Promise<OfflineSigner>;
}

function getKeplr(): KeplrLike | undefined {
  return window.keplr;
}

export function detectWallets(): { keplr: boolean; rabby: boolean } {
  return {
    keplr: typeof window.keplr !== 'undefined',
    rabby: !!(window.ethereum?.isRabby || window.rabby),
  };
}

function chainInfoFromParams(w: ValeditWalletParams): Record<string, unknown> {
  const prefix = w.bech32_prefix || 'cosmos';
  const denom = w.fee_denom || 'uatom';
  return {
    chainId: w.chain_id,
    chainName: w.chain_name || w.chain_id,
    rpc: w.rpc || 'http://127.0.0.1:26657',
    rest: w.rest || 'http://127.0.0.1:1317',
    bip44: { coinType: w.coin_type || 118 },
    bech32Config: {
      bech32PrefixAccAddr: prefix,
      bech32PrefixAccPub: prefix + 'pub',
      bech32PrefixValAddr: prefix + 'valoper',
      bech32PrefixValPub: prefix + 'valoperpub',
      bech32PrefixConsAddr: prefix + 'valcons',
      bech32PrefixConsPub: prefix + 'valconspub',
    },
    currencies: [
      {
        coinDenom: denom.replace(/^u/, '').toUpperCase() || 'ATOM',
        coinMinimalDenom: denom,
        coinDecimals: 6,
      },
    ],
    feeCurrencies: [
      {
        coinDenom: denom.replace(/^u/, '').toUpperCase() || 'ATOM',
        coinMinimalDenom: denom,
        coinDecimals: 6,
        gasPriceStep: { low: 0.01, average: 0.025, high: 0.04 },
      },
    ],
    stakeCurrency: {
      coinDenom: denom.replace(/^u/, '').toUpperCase() || 'ATOM',
      coinMinimalDenom: denom,
      coinDecimals: 6,
    },
    features: ['stargate', 'ibc-transfer'],
  };
}

export async function connectWallet(
  kind: WalletKind,
  params: ValeditWalletParams,
): Promise<{ address: string; signer: OfflineSigner }> {
  if (!params.chain_id) throw new Error('chain_id required');

  const keplr = getKeplr();
  if (!keplr) {
    if (kind === 'rabby') {
      throw new Error('Rabby Cosmos not available — enable Cosmos in Rabby or install Keplr');
    }
    throw new Error('Keplr not found — install the browser extension');
  }

  try {
    await keplr.experimentalSuggestChain(chainInfoFromParams(params));
  } catch {
    // already added
  }
  await keplr.enable(params.chain_id);

  const signer =
    (await keplr.getOfflineSignerAuto?.(params.chain_id)) ??
    keplr.getOfflineSigner(params.chain_id);
  const accounts = await signer.getAccounts();
  if (!accounts.length) throw new Error('wallet has no accounts for this chain');
  return { address: accounts[0].address, signer };
}

export interface EditValidatorMsgInput {
  moniker?: string;
  identity?: string;
  website?: string;
  securityContact?: string;
  details?: string;
  commissionRate?: string;
}

/**
 * Build + sign + broadcast MsgEditValidator via connected wallet.
 */
export async function broadcastEditValidator(
  rpc: string,
  signer: OfflineSigner,
  signerAddress: string,
  valoper: string,
  fields: EditValidatorMsgInput,
  feeDenom: string,
  gasPriceAmount = '0.025',
): Promise<{ transactionHash: string }> {
  if (!rpc) throw new Error('rpc url required for broadcast');
  if (!valoper) throw new Error('valoper required');

  const gasPriceStr = `${gasPriceAmount}${feeDenom || 'uatom'}`;
  const client = await SigningStargateClient.connectWithSigner(rpc, signer, {
    gasPrice: GasPrice.fromString(gasPriceStr),
  });

  const msg: MsgEditValidatorEncodeObject = {
    typeUrl: '/cosmos.staking.v1beta1.MsgEditValidator',
    value: {
      description: {
        moniker: fields.moniker ?? DO_NOT_MODIFY,
        identity: fields.identity ?? DO_NOT_MODIFY,
        website: fields.website ?? DO_NOT_MODIFY,
        securityContact: fields.securityContact ?? DO_NOT_MODIFY,
        details: fields.details ?? DO_NOT_MODIFY,
      },
      validatorAddress: valoper,
      commissionRate: fields.commissionRate ?? '',
      minSelfDelegation: '', // create-time only; empty = do not modify
    },
  };

  const result = await client.signAndBroadcast(
    signerAddress,
    [msg],
    'auto',
    'vOps vAleditor',
  );
  if (result.code !== 0) {
    throw new Error(result.rawLog || `tx failed code=${result.code}`);
  }
  return { transactionHash: result.transactionHash };
}

// re-export for fee display helpers if needed later
export { calculateFee, GasPrice };
