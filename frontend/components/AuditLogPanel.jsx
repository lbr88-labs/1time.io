import {useEffect, useState} from 'react';
import {Constants, hashSecretKey} from '../utils/util';
import {getAuditLog} from '../utils/fileApi';

const POLL_INTERVAL_MS = 15_000;
const MAX_POLL_INTERVAL_MS = 120_000;

function formatTimestamp(unixSeconds) {
    if (!unixSeconds) {
        return 'Unknown';
    }

    return new Date(unixSeconds * 1000).toLocaleString();
}

function parseAuditLinkKey(linkKey) {
    if (!linkKey || linkKey.length <= Constants.randomKeyLen + 1) {
        return null;
    }

    const kindPrefix = linkKey.charAt(0);
    const kind = kindPrefix === 'f' ? 'file' : kindPrefix === 't' ? 'text' : '';
    if (!kind) {
        return null;
    }

    const auditRandomKey = linkKey.slice(1, Constants.randomKeyLen + 1);
    const id = linkKey.slice(Constants.randomKeyLen + 1);
    if (!auditRandomKey || !id) {
        return null;
    }

    return {kind, auditRandomKey, id};
}

export default function AuditLogPanel({
    auditLinkKey = '',
    heading = 'Creator audit log',
    emptyState = 'No audit events have been recorded yet.',
}) {
    const [status, setStatus] = useState(auditLinkKey ? 'loading' : 'invalid');
    const [auditData, setAuditData] = useState(null);

    useEffect(() => {
        const parsed = parseAuditLinkKey(auditLinkKey);
        setAuditData(null);
        if (!parsed) {
            setStatus('invalid');
            return;
        }

        setStatus('loading');
        const {id, kind, auditRandomKey} = parsed;
        const controller = new AbortController();
        const {signal} = controller;
        let auditHashedKey;
        let timer;
        let running = false;
        let delay = POLL_INTERVAL_MS;
        let nextPoll = Date.now();

        function schedule() {
            if (document.hidden || signal.aborted || running || timer !== undefined) return;
            const remaining = nextPoll - Date.now();
            if (remaining <= 0) {
                void loadAudit();
                return;
            }
            timer = window.setTimeout(() => {
                timer = undefined;
                if (!document.hidden) void loadAudit();
            }, remaining);
        }

        async function loadAudit() {
            running = true;
            let succeeded;
            try {
                auditHashedKey ??= await hashSecretKey(auditRandomKey);
                if (signal.aborted || document.hidden) return;
                const data = await getAuditLog(id, kind, auditHashedKey, signal);
                if (signal.aborted) return;

                succeeded = data.status === 'ok';
                setAuditData(succeeded ? data : null);
                setStatus(succeeded ? 'ready' : data.status || 'error');
            } catch {
                succeeded = false;
                if (!signal.aborted) {
                    setAuditData(null);
                    setStatus('error');
                }
            } finally {
                running = false;
                if (!signal.aborted && succeeded !== undefined) {
                    delay = succeeded ? POLL_INTERVAL_MS : Math.min(delay * 2, MAX_POLL_INTERVAL_MS);
                    nextPoll = Date.now() + delay;
                }
                schedule();
            }
        }

        function handleVisibilityChange() {
            if (document.hidden) {
                window.clearTimeout(timer);
                timer = undefined;
            } else {
                schedule();
            }
        }

        document.addEventListener('visibilitychange', handleVisibilityChange);
        schedule();
        return () => {
            document.removeEventListener('visibilitychange', handleVisibilityChange);
            window.clearTimeout(timer);
            controller.abort();
        };
    }, [auditLinkKey]);

    if (status === 'loading') {
        return (
            <div className="message-panel audit-summary-panel">
                <div className="message-panel-header">{heading}</div>
                <div className="message-panel-body audit-page-loading">Loading audit log...</div>
            </div>
        );
    }

    if (status !== 'ready' || !auditData) {
        return (
            <div className="message-panel audit-summary-panel">
                <div className="message-panel-header">{heading}</div>
                <div className="message-panel-body">
                    <p className="form-help">This audit link is invalid, expired, or unavailable.</p>
                </div>
            </div>
        );
    }

    return (
        <div className="audit-page">
            <div className="message-panel audit-summary-panel">
                <div className="message-panel-header">{heading}</div>
                <div className="message-panel-body audit-summary-grid">
                    <div className="audit-summary-item">
                        <span className="audit-summary-label">Type</span>
                        <strong>{auditData.kind === 'file' ? 'File share' : 'Text secret'}</strong>
                    </div>
                    <div className="audit-summary-item">
                        <span className="audit-summary-label">Created</span>
                        <strong>{formatTimestamp(auditData.createdAt)}</strong>
                    </div>
                    <div className="audit-summary-item">
                        <span className="audit-summary-label">Expires</span>
                        <strong>{formatTimestamp(auditData.expiresAt)}</strong>
                    </div>
                    <div className="audit-summary-item">
                        <span className="audit-summary-label">Opened</span>
                        <strong>{auditData.successfulReads}</strong>
                    </div>
                </div>
            </div>

            <div className="message-panel">
                <div className="message-panel-header">Access events</div>
                <div className="message-panel-body">
                    {auditData.events?.length ? (
                        <div className="audit-events">
                            {auditData.events.map((event, index) => (
                                <div className="audit-event-row" key={`${event.timestamp}-${event.eventType}-${index}`}>
                                    <div>
                                        <p className="audit-event-type">{event.eventType}</p>
                                        <p className="audit-event-time">{formatTimestamp(event.timestamp)}</p>
                                    </div>
                                    <div className="audit-event-meta">
                                        {event.country && <p>{event.country}</p>}
                                        <p>{event.network || 'Unknown network'}</p>
                                        <p>{event.userAgent || 'Unknown browser'}</p>
                                    </div>
                                </div>
                            ))}
                        </div>
                    ) : (
                        <p className="form-help">{emptyState}</p>
                    )}
                </div>
            </div>
        </div>
    );
}
