import {readFile} from 'node:fs/promises';
import {JSDOM} from 'jsdom';

const path = process.argv[2] ?? new URL('../dist/index.html', import.meta.url);
const {document} = new JSDOM(await readFile(path, 'utf8')).window;
const problems = [];

function check(root) {
    for (const element of root.querySelectorAll('*')) {
        if (element.localName === 'script' && (!element.getAttribute('src')?.trim() || element.textContent.trim())) {
            problems.push('inline script');
        }
        for (const {name, value} of element.attributes) {
            if (/^on[a-z]/i.test(name)) {
                problems.push(`inline event handler (${name})`);
            }
            if (/^(?:href|xlink:href|src|action|formaction)$/i.test(name) &&
                /^javascript:/i.test(value.replace(/[\t\n\r]/g, '').trimStart())) {
                problems.push(`javascript: URL (${name})`);
            }
        }
        if (element.localName === 'template' && element.content) {
            check(element.content);
        }
    }
}

check(document);
if (problems.length) {
    console.error(`Strict script CSP check failed:\n- ${problems.join('\n- ')}`);
    process.exitCode = 1;
} else {
    console.log('Strict script CSP check passed.');
}
