import {useEffect, useLayoutEffect, useRef, useState} from 'react';
import {copyTextToClipboard} from '../utils/util';

function readerCloseMessage(reason) {
  switch (reason) {
    case 'sender_left': return 'The sender went offline. Ask them for a new live share link.';
    case 'expired': return 'This live share has expired. Ask the sender for a new link.';
    case 'delivered': return 'This live share has already ended.';
    case 'reader_left': return 'The reader disconnected. This live share has ended.';
    case 'shutdown': return 'The server restarted. Ask the sender for a new link.';
    default: return 'The live share connection closed before you received the secret.';
  }
}

export default function LiveShareReader() {
  const fragment = useRef('');
  const [view, setView] = useState({phase: 'connecting'});
  const [copyStatus, setCopyStatus] = useState('');

  useLayoutEffect(() => {
    const {hash, pathname, search} = window.location;
    if (!hash) return;
    fragment.current = hash;
    window.history.replaceState(window.history.state, '', `${pathname}${search}`);
  }, []);

  useEffect(() => {
    let cancelled = false;
    let socket;

    function close() {
      cancelled = true;
      socket?.close();
    }

    function fail(message) {
      if (cancelled) return;
      close();
      setView({phase: 'error', message});
    }

    async function connect() {
      try {
        const [protocol, {liveErrorMessage, openLiveSocket, sendLiveMessage}] = await Promise.all([
          import('../utils/liveProtocol.mjs'),
          import('../utils/liveClient'),
        ]);
        if (cancelled) return;
        let link = protocol.parseLiveLink(fragment.current);
        fragment.current = '';
        if (!link) {
          fail('This live share link is missing or invalid. Ask the sender for a new link.');
          return;
        }
        const {roomId} = link;
        let ownKeys = await protocol.generateLiveKeyPair();
        if (cancelled) return;
        let session;
        let received = false;
        socket = openLiveSocket('reader', {
          onOpen: () => {
            sendLiveMessage(socket, {type: 'hello', pub: ownKeys.publicKeyB64});
            setView({phase: 'joining'});
          },
          onMessage: async message => {
            if (cancelled || received) return;
            switch (message.type) {
              case 'hello':
                try {
                  session = await protocol.deriveLiveSession(ownKeys.privateKey, roomId, message.pub, ownKeys.publicKeyB64, link.linkKey);
                  ownKeys = null;
                  link = null;
                  if (cancelled) return;
                  const mac = await protocol.createReaderConfirmation(session.confirmKey);
                  if (!cancelled && sendLiveMessage(socket, {type: 'confirm', mac})) {
                    setView({phase: 'waiting', code: session.code});
                  }
                } catch {
                  fail('Could not verify the live share connection. Ask the sender for a new link.');
                }
                break;
              case 'secret':
                try {
                  const secret = await protocol.decryptLiveSecret(session.aesKey, roomId, message.payload);
                  if (cancelled) return;
                  received = true;
                  session = null;
                  sendLiveMessage(socket, {type: 'received'});
                  setView({phase: 'received', secret});
                } catch {
                  fail('Could not decrypt the secret. Ask the sender for a new live share link.');
                }
                break;
              case 'denied':
                fail('The sender denied your request to read this secret.');
                break;
              case 'closed':
                fail(readerCloseMessage(message.reason));
                break;
              case 'error':
                fail(liveErrorMessage(message.code));
                break;
            }
          },
          onDisconnect: () => {
            if (!received) fail(readerCloseMessage());
          },
        }, roomId);
      } catch {
        fail('Could not open the live share. Use a browser that supports Web Crypto on a secure connection.');
      }
    }

    connect();
    return close;
  }, []);

  return (
    <section className="live-share" aria-label="Read a live secret">
      <div className="home-hero"><h1>Live Share</h1></div>
      {view.phase === 'connecting' && <p role="status">Connecting to the live share…</p>}
      {view.phase === 'joining' && <p role="status">Setting up the verification code…</p>}
      {view.phase === 'waiting' && (
        <div role="status">
          <p>Waiting for the sender to approve. Read this code to the sender:</p>
          <p className="live-code">{view.code}</p>
        </div>
      )}
      {view.phase === 'error' && <p role="alert">{view.message}</p>}
      {view.phase === 'received' && (
        <div className="message-panel">
          <h2 className="message-panel-header">Your secret message</h2>
          <div className="message-panel-body"><pre>{view.secret}</pre></div>
          <div className="message-panel-footer">
            <button type="button" className="btn btn-primary" onClick={async () => {
              setCopyStatus(await copyTextToClipboard(view.secret) ? 'Secret copied.' : 'Could not copy the secret. Select it to copy it manually.');
            }}>Copy secret</button>
          </div>
          {copyStatus && <p className="live-note live-copy-status" role="status">{copyStatus}</p>}
        </div>
      )}
    </section>
  );
}
