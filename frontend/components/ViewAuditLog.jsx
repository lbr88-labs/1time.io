import {useLinkKey} from '../utils/linkFragment';
import AuditLogPanel from './AuditLogPanel';

export default function ViewAuditLog() {
    const linkKey = useLinkKey();

    return (
        <AuditLogPanel
            auditLinkKey={linkKey}
            heading="Creator audit log"
            emptyState="No opens have been recorded yet."
        />
    );
}
