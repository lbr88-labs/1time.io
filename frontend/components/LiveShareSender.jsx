import {useEffect, useRef, useState} from 'react';
import {liveErrorMessage, openLiveSocket, sendLiveMessage} from '../utils/liveClient';
import {buildLiveLink, deriveLiveSession, encryptLiveSecret, generateLiveKeyPair, verifyReaderConfirmation} from '../utils/liveProtocol.mjs';
import {getRandomString, ProtocolConstants} from '../utils/protocol.mjs';
import {createQrSvg} from '../utils/qr';
import {copyTextToClipboard} from '../utils/util';

const MAX_SECRET_LENGTH = 32_000;

function warnBeforeUnload(event) {
  event.preventDefault();
  event.returnValue = true;
}

function senderCloseMessage(reason) {
  switch (reason) {
    case 'expired': return 'This live share has expired.';
    case 'reader_left': return 'The reader disconnected before confirming receipt. This live share has ended.';
    case 'sender_left': return 'The sender disconnected. This live share has ended.';
    case 'delivered': return 'This live share has ended.';
    case 'shutdown': return 'The server restarted. Start a new live share.';
    default: return 'The live share connection closed before delivery was confirmed.';
  }
}

function ReaderDetails({info}) {
  return (
    <dl className="live-details">
      <dt>IP</dt><dd>{info.ip || 'Unknown'}</dd>
      <dt>Network</dt><dd>{info.network || 'Unknown'}</dd>
      <dt>Country</dt><dd>{info.country || 'Unknown'}</dd>
      <dt>Browser</dt><dd>{info.userAgent || 'Unknown'}</dd>
    </dl>
  );
}

function LiveLink({link}) {
  const [copyStatus, setCopyStatus] = useState('');
  const [qr, setQr] = useState(null);
  const [qrStatus, setQrStatus] = useState('');

  async function toggleQr() {
    if (qr) {
      setQr(null);
      return;
    }
    setQrStatus('Loading QR code…');
    try {
      const svg = await createQrSvg(link);
      setQr(`data:image/svg+xml,${encodeURIComponent(svg)}`);
      setQrStatus('');
    } catch {
      setQrStatus('Could not generate the QR code. Copy the link instead.');
    }
  }

  return (
    <div className="live-link">
      <label className="form-label" htmlFor="live-share-link">Live share link</label>
      <input id="live-share-link" className="link-display-input" value={link} readOnly onFocus={event => event.target.select()} />
      <div className="live-actions">
        <button type="button" className="btn btn-primary" onClick={async () => {
          setCopyStatus(await copyTextToClipboard(link) ? 'Link copied.' : 'Could not copy the link. Select it to copy it manually.');
        }}>Copy link</button>
        <button type="button" className="btn btn-secondary" onClick={toggleQr} disabled={qrStatus === 'Loading QR code…'}>
          {qr ? 'Hide QR code' : 'Show QR code'}
        </button>
      </div>
      {(copyStatus || qrStatus) && <p className="live-note" role="status">{qrStatus || copyStatus}</p>}
      {qr && <img className="live-qr" src={qr} alt="QR code for the live share link" />}
      <p className="live-note">Keep this tab open. Nothing is stored on the server; the secret is sent only when you approve.</p>
    </div>
  );
}

export default function LiveShareSender() {
  const [secret, setSecret] = useState('');
  const [view, setView] = useState({phase: 'form'});
  const active = useRef(null);

  function stopShare() {
    const share = active.current;
    active.current = null;
    window.removeEventListener('beforeunload', warnBeforeUnload);
    if (share) {
      share.reader = null;
      share.linkKey = null;
      share.socket.close();
    }
  }

  useEffect(() => stopShare, []);

  function fail(message) {
    stopShare();
    setSecret('');
    setView({phase: 'error', message});
  }

  function start(event) {
    event.preventDefault();
    if (active.current || !secret.length || secret.length > MAX_SECRET_LENGTH) return;
    setView({phase: 'connecting'});

    try {
      const share = {linkKey: getRandomString(ProtocolConstants.randomKeyLen)};
      const isCurrent = () => active.current === share;
      share.socket = openLiveSocket('sender', {
        onMessage: message => {
          if (!isCurrent()) return;
          switch (message.type) {
            case 'room': {
              share.roomId = message.room;
              window.addEventListener('beforeunload', warnBeforeUnload);
              const link = buildLiveLink(window.location.origin, share.linkKey, share.roomId);
              setView({phase: 'open', link, message: 'Waiting for a reader to open the link.'});
              break;
            }
            case 'reader': {
              const reader = {info: message.info, status: 'checking'};
              share.reader = reader;
              setView(current => ({...current, info: reader.info, verification: reader.status, code: null}));
              prepareReader(share, reader, message.pub);
              break;
            }
            case 'confirm':
              if (share.reader?.status === 'checking' && share.reader.session) verifyReader(share, share.reader, message.mac);
              break;
            case 'reader_left':
              share.reader = null;
              setView(current => ({phase: 'open', link: current.link, message: 'The reader disconnected. The link can still be opened by another reader.'}));
              break;
            case 'delivered': {
              const info = share.reader?.info;
              stopShare();
              setSecret('');
              setView({phase: 'delivered', info});
              break;
            }
            case 'closed':
              fail(senderCloseMessage(message.reason));
              break;
            case 'error':
              fail(liveErrorMessage(message.code));
              break;
          }
        },
        onDisconnect: () => {
          if (isCurrent()) fail(senderCloseMessage());
        },
      });
      active.current = share;
    } catch {
      fail('Could not start a live share. Use a browser that supports Web Crypto on a secure connection.');
    }
  }

  function isPending(share, reader) {
    return active.current === share && share.reader === reader;
  }

  async function prepareReader(share, reader, readerPubB64) {
    try {
      const {privateKey, publicKeyB64} = await generateLiveKeyPair();
      if (!isPending(share, reader)) return;
      const session = await deriveLiveSession(privateKey, share.roomId, publicKeyB64, readerPubB64, share.linkKey);
      if (!isPending(share, reader)) return;
      reader.session = session;
      setView(current => ({...current, code: session.code}));
      sendLiveMessage(share.socket, {type: 'hello', pub: publicKeyB64});
    } catch {
      if (isPending(share, reader)) setVerification(reader, false);
    }
  }

  function setVerification(reader, verified) {
    reader.status = verified ? 'verified' : 'failed';
    setView(current => ({...current, verification: reader.status}));
  }

  async function verifyReader(share, reader, mac) {
    let verified = false;
    try {
      verified = await verifyReaderConfirmation(reader.session.confirmKey, mac);
    } catch {
      // A malformed MAC is a failed link check too.
    }
    if (isPending(share, reader)) setVerification(reader, verified);
  }

  async function release() {
    const share = active.current;
    const reader = share?.reader;
    if (reader?.status !== 'verified') return;
    reader.status = 'releasing';
    setView(current => ({...current, verification: 'releasing'}));
    try {
      const payload = await encryptLiveSecret(reader.session.aesKey, share.roomId, secret);
      if (!isPending(share, reader) || !sendLiveMessage(share.socket, {type: 'release', payload})) return;
      reader.session = null;
      share.linkKey = null;
      setView({phase: 'released', info: reader.info, message: 'Secret sent. Waiting for the reader to confirm receipt.'});
    } catch {
      if (isPending(share, reader)) fail('Could not send the encrypted secret.');
    }
  }

  function deny() {
    const share = active.current;
    if (!share?.reader || share.reader.status === 'releasing') return;
    if (!sendLiveMessage(share.socket, {type: 'deny'})) return;
    share.reader = null;
    setView(current => ({phase: 'open', link: current.link, message: 'Reader denied. The link can still be opened by another reader.'}));
  }

  function reset() {
    stopShare();
    setSecret('');
    setView({phase: 'form'});
  }

  return (
    <section className="live-share" aria-label="Send a live secret">
      <div className="home-hero">
        <h1>Live Share</h1>
        <p className="home-intro">Share a secret directly with someone who is online now.</p>
      </div>
      {view.phase === 'form' && (
        <form onSubmit={start} autoComplete="off">
          <div className="form-field">
            <label className="form-label" htmlFor="live-share-secret">Your secret message</label>
            <textarea id="live-share-secret" className="form-textarea" value={secret} maxLength={MAX_SECRET_LENGTH}
              spellCheck={false} autoComplete="off" autoCorrect="off" autoCapitalize="off" onChange={event => setSecret(event.target.value)} />
          </div>
          <button type="submit" className="btn btn-primary btn-lg" disabled={!secret.length}>Start live share</button>
        </form>
      )}
      {view.phase === 'connecting' && <p role="status">Opening your live share…</p>}
      {view.phase === 'open' && <LiveLink link={view.link} />}
      {view.phase === 'delivered' && <h2 className="live-verified" role="status">Delivered</h2>}
      {view.info ? (
        <div className="live-reader-details">
          <h2>Reader details</h2>
          <ReaderDetails info={view.info} />
          {view.phase === 'open' && (
            <>
              {view.code && <>
                <p className="live-note">Ask the reader to read this code to you. Release only if it matches all four words.</p>
                <p className="live-code">{view.code}</p>
              </>}
              <p role="status" className={view.verification === 'verified' ? 'live-verified' : 'live-note'}>
                {view.verification === 'verified' ? 'Link verified' : view.verification === 'failed'
                  ? 'Link check failed: do not release' : view.verification === 'releasing' ? 'Encrypting secret…' : 'Checking the link…'}
              </p>
              <div className="live-actions">
                <button type="button" className="btn btn-primary" disabled={view.verification !== 'verified'} onClick={release}>Release</button>
                <button type="button" className="btn btn-secondary" disabled={view.verification === 'releasing'} onClick={deny}>Deny</button>
              </div>
            </>
          )}
        </div>
      ) : null}
      {view.message && !(view.phase === 'open' && view.info) && (
        <p className="live-note" role={view.phase === 'error' ? 'alert' : 'status'}>{view.message}</p>
      )}
      {(view.phase === 'delivered' || view.phase === 'error' || (view.phase === 'open' && !view.info)) && (
        <button type="button" className="btn btn-secondary" onClick={reset}>Start a new live share</button>
      )}
    </section>
  );
}
