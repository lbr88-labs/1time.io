import {useState} from 'react';

export default function PassphraseInput({id, value, onChange, placeholder, autoFocus}) {
    const [visible, setVisible] = useState(false);

    return (
        <div className="form-label-row passphrase-field">
            <input
                className="form-input"
                id={id}
                value={value}
                onChange={onChange}
                placeholder={placeholder}
                autoFocus={autoFocus}
                type={visible ? 'text' : 'password'}
                spellCheck={false}
                autoComplete="off"
                autoCorrect="off"
                autoCapitalize="off"
            />
            <button
                className="passphrase-action-btn"
                type="button"
                aria-controls={id}
                onClick={() => setVisible(!visible)}
            >
                {visible ? 'Hide passphrase' : 'Show passphrase'}
            </button>
        </div>
    );
}
