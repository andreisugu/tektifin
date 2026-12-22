/* Tektifin first-run onboarding: shows a "create admin" card only when the
 * server reports needs_setup. Existing installs pay one tiny fetch and zero
 * DOM work. Zero dependencies; plain ES2017. */
(function () {
  'use strict';

  function ready(fn) {
    if (document.readyState === 'loading') {
      document.addEventListener('DOMContentLoaded', fn);
    } else {
      fn();
    }
  }

  ready(function () {
    fetch('/api/setup/status', { headers: { Accept: 'application/json' } })
      .then(function (res) { return res.ok ? res.json() : null; })
      .then(function (data) {
        if (!data || data.needs_setup !== true) return; // configured install: stay invisible
        renderSetupCard();
      })
      .catch(function () { /* probe failed: show nothing, never block sign-in */ });
  });

  function el(tag, attrs, text) {
    var node = document.createElement(tag);
    if (attrs) Object.keys(attrs).forEach(function (k) { node.setAttribute(k, attrs[k]); });
    if (text != null) node.textContent = text;
    return node;
  }

  function renderSetupCard() {
    if (document.getElementById('tekt-setup-overlay')) return;

    var style = el('style');
    style.textContent =
      '#tekt-setup-overlay{position:fixed;inset:0;z-index:99999;display:flex;align-items:center;justify-content:center;' +
      'background:rgba(3,4,6,.82);backdrop-filter:blur(6px);padding:20px;font-family:var(--font-sans,sans-serif)}' +
      '#tekt-setup-card{width:100%;max-width:400px;background:var(--surface-2,#12151c);color:var(--ink,#f6f5f1);' +
      'border:1px solid var(--hairline,rgba(255,255,255,.08));border-radius:var(--radius-xl,20px);' +
      'box-shadow:var(--shadow-xl,0 32px 84px rgba(0,0,0,.8));padding:28px}' +
      '#tekt-setup-card h1{font-size:20px;margin:0 0 6px}' +
      '#tekt-setup-card p.sub{color:var(--ink-2,#a3a8b4);font-size:13px;margin:0 0 20px}' +
      '#tekt-setup-card label{display:block;font-size:12px;color:var(--ink-2,#a3a8b4);margin:14px 0 6px}' +
      '#tekt-setup-card input{width:100%;padding:10px 12px;border-radius:var(--radius-sm,8px);font-size:14px;' +
      'background:var(--surface-1,#0b0d11);color:var(--ink,#f6f5f1);border:1px solid var(--hairline-hi,rgba(255,255,255,.16));outline:none}' +
      '#tekt-setup-card input:focus{border-color:var(--amber-ring,rgba(232,168,73,.44))}' +
      '#tekt-setup-error{color:var(--danger,#f43f5e);font-size:13px;min-height:18px;margin:12px 0 0}' +
      '#tekt-setup-ok{color:var(--emerald,#4ade80);font-size:13px;min-height:18px;margin:12px 0 0}' +
      '#tekt-setup-submit{margin-top:18px;width:100%;padding:11px;font-size:14px;font-weight:600;cursor:pointer;' +
      'border:none;border-radius:var(--radius-sm,8px);background:var(--amber,#e8a849);color:var(--amber-ink,#0a0907)}' +
      '#tekt-setup-submit:disabled{opacity:.55;cursor:default}';
    document.head.appendChild(style);

    var overlay = el('div', { id: 'tekt-setup-overlay' });
    var card = el('div', {
      id: 'tekt-setup-card', role: 'dialog', 'aria-modal': 'true',
      'aria-labelledby': 'tekt-setup-title'
    });
    card.appendChild(el('h1', { id: 'tekt-setup-title' }, 'Welcome to Tektifin'));
    card.appendChild(el('p', { class: 'sub' }, 'Create the administrator account to finish setting up this server.'));

    function field(parent, id, label, type, name, autocomplete) {
      var lab = el('label', { for: id }, label);
      var input = el('input', {
        id: id, type: type, name: name, autocomplete: autocomplete,
        required: 'required', maxlength: type === 'text' ? '64' : '72'
      });
      parent.appendChild(lab);
      parent.appendChild(input);
      return input;
    }

    var form = el('form', { novalidate: 'novalidate' });
    var userInput = field(form, 'tekt-setup-user', 'Username', 'text', 'username', 'username');
    var passInput = field(form, 'tekt-setup-pass', 'Password (min 8 characters)', 'password', 'new-password', 'new-password');
    var confirmInput = field(form, 'tekt-setup-confirm', 'Confirm password', 'password', 'new-password', 'new-password');
    var errBox = el('p', { id: 'tekt-setup-error', role: 'alert', 'aria-live': 'polite' });
    var okBox = el('p', { id: 'tekt-setup-ok', role: 'status', 'aria-live': 'polite' });
    var submit = el('button', { id: 'tekt-setup-submit', type: 'submit' }, 'Create admin account');
    form.appendChild(errBox);
    form.appendChild(okBox);
    form.appendChild(submit);
    card.appendChild(form);
    overlay.appendChild(card);
    document.body.appendChild(overlay);
    userInput.focus();

    function fail(msg) {
      errBox.textContent = msg;
      okBox.textContent = '';
    }

    form.addEventListener('submit', function (ev) {
      ev.preventDefault(); // Enter in any field lands here too
      errBox.textContent = '';
      okBox.textContent = '';
      var username = userInput.value.trim();
      var password = passInput.value;
      if (!username) return fail('Username is required.');
      if (/\s/.test(username)) return fail('Username must not contain whitespace.');
      if (password.length < 8) return fail('Password must be at least 8 characters.');
      if (password !== confirmInput.value) return fail('Passwords do not match.');

      submit.disabled = true;
      submit.textContent = 'Creating…';
      fetch('/api/setup/admin', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
        body: JSON.stringify({ username: username, password: password })
      })
        .then(function (res) {
          return res.json().catch(function () { return {}; }).then(function (data) {
            return { status: res.status, data: data };
          });
        })
        .then(function (out) {
          if (out.status === 201 && out.data && out.data.ok) {
            okBox.textContent = 'Admin account created. Loading sign-in…';
            errBox.textContent = '';
            setTimeout(function () { window.location.reload(); }, 900);
            return;
          }
          submit.disabled = false;
          submit.textContent = 'Create admin account';
          if (out.status === 403) {
            // Someone else finished setup first: drop the card and reload so
            // the normal sign-in form shows instead of a dead end.
            okBox.textContent = 'Setup was already completed. Loading sign-in…';
            setTimeout(function () { window.location.reload(); }, 900);
            return;
          }
          fail((out.data && out.data.error) || 'Setup failed (HTTP ' + out.status + ').');
        })
        .catch(function () {
          submit.disabled = false;
          submit.textContent = 'Create admin account';
          fail('Network error — could not reach the server.');
        });
    });
  }
})();
