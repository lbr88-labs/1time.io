import {describe, expect, it} from 'vitest';
import {
  buildLiveLink, createReaderConfirmation, decryptLiveSecret, deriveLiveSession,
  encryptLiveSecret, generateLiveKeyPair, parseLiveLink, verifyReaderConfirmation,
} from '../utils/liveProtocol.mjs';

const roomId = '0123456789abcdef0123456789abcdef';
const linkKey = 'abcdefghijklmnopqrst';
const otherLinkKey = 'abcdefghijklmnopqrs_';

async function endpoints() {
  return Promise.all([generateLiveKeyPair(), generateLiveKeyPair()]);
}

const derive = (own, sender, reader, key = linkKey) =>
  deriveLiveSession(own.privateKey, roomId, sender.publicKeyB64, reader.publicKeyB64, key);

describe('live share protocol', () => {
  it('lets both peers compare the same code and authenticate and decrypt the secret', async () => {
    const [sender, reader] = await endpoints();
    const [senderSession, readerSession] = await Promise.all([
      derive(sender, sender, reader),
      derive(reader, sender, reader),
    ]);
    expect(readerSession.code).toMatch(/^[A-Z][a-z]+(?:-[A-Z][a-z]+){3}$/);
    expect(senderSession.code).toBe(readerSession.code);
    const mac = await createReaderConfirmation(readerSession.confirmKey);
    expect(await verifyReaderConfirmation(senderSession.confirmKey, mac)).toBe(true);
    const secret = '\ufeff  Blå nøgle 🔐\n';
    const payload = await encryptLiveSecret(senderSession.aesKey, roomId, secret);
    expect(await decryptLiveSecret(readerSession.aesKey, roomId, payload)).toBe(secret);
    await expect(decryptLiveSecret(readerSession.aesKey, 'ffffffffffffffffffffffffffffffff', payload)).rejects.toThrow();
  });

  it('rejects confirmation and decryption when the reader has a different link key', async () => {
    const [sender, reader] = await endpoints();
    const [senderSession, readerSession] = await Promise.all([
      derive(sender, sender, reader),
      derive(reader, sender, reader, otherLinkKey),
    ]);
    expect(senderSession.code).not.toBe(readerSession.code);
    const mac = await createReaderConfirmation(readerSession.confirmKey);
    expect(await verifyReaderConfirmation(senderSession.confirmKey, mac)).toBe(false);
    const payload = await encryptLiveSecret(senderSession.aesKey, roomId, 'not for this reader');
    await expect(decryptLiveSecret(readerSession.aesKey, roomId, payload)).rejects.toThrow();
  });

  it('shows different codes if the relay substitutes a public key', async () => {
    const [sender, reader, substitute] = await Promise.all([
      generateLiveKeyPair(), generateLiveKeyPair(), generateLiveKeyPair(),
    ]);
    const [senderSession, readerSession] = await Promise.all([
      derive(sender, sender, substitute),
      derive(reader, sender, reader),
    ]);
    expect(senderSession.code).not.toBe(readerSession.code);
    expect(await verifyReaderConfirmation(
      senderSession.confirmKey, await createReaderConfirmation(readerSession.confirmKey),
    )).toBe(false);
  });

  it('puts all key material in the link fragment and rejects an invalid room ID', () => {
    const origin = 'https://share.example';
    const link = buildLiveLink(origin, linkKey, roomId);
    expect(link).toBe('https://share.example/l/#abcdefghijklmnopqrst0123456789abcdef0123456789abcdef');
    expect(parseLiveLink(new URL(link).hash)).toEqual({linkKey, roomId});
    expect(parseLiveLink(`#${linkKey}${roomId.toUpperCase()}`)).toBeNull();
  });
});
