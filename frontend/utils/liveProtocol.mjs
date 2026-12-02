import wordlist from './wordlist.js';

const encoder = new TextEncoder();
const decoder = new TextDecoder('utf-8', {ignoreBOM: true});
const version = '1time-live:v1';
const salt = encoder.encode(version);
const confirmMessage = encoder.encode('reader-confirm');
const ecdh = {name: 'ECDH', namedCurve: 'P-256'};
const aes = {name: 'AES-GCM', length: 256};
const hmac = {name: 'HMAC', hash: 'SHA-256', length: 256};
const ownPublicKeys = new WeakMap();

function encodeBase64Url(bytes) {
  let binary = '';
  for (let offset = 0; offset < bytes.length; offset += 0x8000) {
    binary += String.fromCharCode(...bytes.subarray(offset, offset + 0x8000));
  }
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

function decodeBase64Url(text) {
  if (!/^[A-Za-z0-9_-]+$/.test(text)) throw new Error('Invalid base64url');
  return Uint8Array.from(atob(text.replace(/-/g, '+').replace(/_/g, '/')), char => char.charCodeAt(0));
}

export async function generateLiveKeyPair() {
  const {publicKey, privateKey} = await crypto.subtle.generateKey(ecdh, false, ['deriveBits']);
  const raw = await crypto.subtle.exportKey('raw', publicKey);
  const publicKeyB64 = encodeBase64Url(new Uint8Array(raw));
  ownPublicKeys.set(privateKey, publicKeyB64);
  return {privateKey, publicKeyB64};
}

export async function deriveLiveSession(myPrivateKey, roomId, senderPubB64, readerPubB64, linkKey) {
  const ownPubB64 = ownPublicKeys.get(myPrivateKey);
  const peerPubB64 = ownPubB64 === senderPubB64 ? readerPubB64 : senderPubB64;
  if (!ownPubB64 || (ownPubB64 !== senderPubB64 && ownPubB64 !== readerPubB64)) {
    throw new Error('Local public key is missing from the transcript');
  }

  const peer = await crypto.subtle.importKey('raw', decodeBase64Url(peerPubB64), ecdh, false, []);
  const shared = new Uint8Array(await crypto.subtle.deriveBits({name: 'ECDH', public: peer}, myPrivateKey, 256));
  const linkBytes = encoder.encode(linkKey);
  const ikm = new Uint8Array(shared.length + linkBytes.length);
  ikm.set(shared);
  ikm.set(linkBytes, shared.length);
  const baseKey = await crypto.subtle.importKey('raw', ikm, 'HKDF', false, ['deriveKey', 'deriveBits']);
  const transcript = `${version}|${roomId}|${senderPubB64}|${readerPubB64}`;
  const hkdf = label => ({name: 'HKDF', hash: 'SHA-256', salt, info: encoder.encode(`${label}|${transcript}`)});
  const [aesKey, confirmKey, sas] = await Promise.all([
    crypto.subtle.deriveKey(hkdf('enc'), baseKey, aes, false, ['encrypt', 'decrypt']),
    crypto.subtle.deriveKey(hkdf('confirm'), baseKey, hmac, false, ['sign', 'verify']),
    crypto.subtle.deriveBits(hkdf('sas'), baseKey, 128),
  ]);

  const indices = new DataView(sas);
  const words = [];
  for (let offset = 0; offset < indices.byteLength; offset += 4) {
    const word = wordlist[indices.getUint32(offset) % wordlist.length];
    words.push(word[0].toUpperCase() + word.slice(1));
  }
  return {aesKey, confirmKey, code: words.join('-')};
}

export async function createReaderConfirmation(confirmKey) {
  return encodeBase64Url(new Uint8Array(await crypto.subtle.sign('HMAC', confirmKey, confirmMessage)));
}

export async function verifyReaderConfirmation(confirmKey, mac) {
  return crypto.subtle.verify('HMAC', confirmKey, decodeBase64Url(mac), confirmMessage);
}

function secretCipher(roomId, iv) {
  return {name: 'AES-GCM', iv, additionalData: encoder.encode(`${version}|secret|${roomId}`)};
}

export async function encryptLiveSecret(aesKey, roomId, secret) {
  const iv = crypto.getRandomValues(new Uint8Array(12));
  const ciphertext = await crypto.subtle.encrypt(secretCipher(roomId, iv), aesKey, encoder.encode(secret));
  return `${encodeBase64Url(iv)}.${encodeBase64Url(new Uint8Array(ciphertext))}`;
}

export async function decryptLiveSecret(aesKey, roomId, payload) {
  const [iv, ciphertext, extra] = payload.split('.');
  if (iv.length !== 16 || !ciphertext || extra !== undefined) throw new Error('Invalid live secret payload');
  return decoder.decode(await crypto.subtle.decrypt(
    secretCipher(roomId, decodeBase64Url(iv)), aesKey, decodeBase64Url(ciphertext),
  ));
}

export function buildLiveLink(origin, linkKey, roomId) {
  return `${origin}/l/#${linkKey}${roomId}`;
}

export function parseLiveLink(link) {
  let fragment = link;
  if (!fragment.startsWith('#')) {
    try {
      const url = new URL(link);
      if (!['http:', 'https:'].includes(url.protocol) || !['/l', '/l/'].includes(url.pathname)) return null;
      fragment = url.hash;
    } catch {
      return null;
    }
  }
  const match = /^#([A-Za-z0-9_-]{20})([0-9a-f]{32})$/.exec(fragment);
  return match && {linkKey: match[1], roomId: match[2]};
}
