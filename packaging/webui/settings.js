(() => {
  'use strict';
  const el = id => document.getElementById('uc-' + id);
  const root = document.getElementById('unraid-cli-settings');
  const proof = root.dataset.proof;
  const endpoint = el('endpoint'), policy = el('policy'), issue = el('issue');
  const make = (tag, text) => {
    const node = document.createElement(tag);
    node.textContent = text;
    return node;
  };
  let busy = false, generation, policyVersion;
  function clearSecret() {
    el('secret').textContent = '';
    el('issued').hidden = true;
  }
  async function request(data) {
    const body = new URLSearchParams({csrf_token: proof, request: JSON.stringify(data)});
    const res = await fetch('/plugins/unraid-cli/settings.php', {
      method: 'POST', credentials: 'same-origin', cache: 'no-store',
      headers: {'X-Unraid-CLI-CSRF': proof}, body
    });
    const result = await res.json();
    if (!res.ok || result.error) throw new Error(result.error || 'Settings request failed.');
    return result;
  }
  function editGrants(token) {
    const actions = window.prompt('Allowed actions (comma separated)', (token.actions || []).join(', '));
    if (actions === null) return;
    const targets = window.prompt('Allowed targets (one per line)', (token.targets || []).join('\n'));
    if (targets === null) return;
    act({
      op: 'update', id: token.id,
      actions: actions.split(',').map(s => s.trim()).filter(Boolean),
      targets: targets.split(/\r?\n/).map(s => s.trim()).filter(Boolean)
    });
  }
  function tokenTable(tokens) {
    const table = document.createElement('table');
    const head = table.createTHead().insertRow();
    for (const title of ['Token', 'Allowed actions', 'Allowed targets', 'Status', 'Manage']) head.append(make('th', title));
    const body = table.createTBody();
    for (const token of tokens) {
      const row = body.insertRow();
      for (const text of [token.label || token.id, token.actions ? token.actions.join(', ') : 'All',
        token.targets ? token.targets.join(', ') : 'All', token.revoked ? 'Revoked' : 'Active']) {
        row.insertCell().textContent = text;
      }
      const buttons = row.insertCell();
      if (!token.revoked) {
        const edit = make('button', 'Edit');
        edit.type = 'button';
        edit.onclick = () => editGrants(token);
        buttons.append(edit);
        for (const op of ['rotate','revoke']) {
          const button = make('button', op === 'rotate' ? 'Rotate' : 'Revoke');
          button.type = 'button';
          button.onclick = () => {
            if (window.confirm(button.textContent + ' the token "' + (token.label || token.id) + '"?')) act({op, id:token.id});
          };
          buttons.append(button);
        }
      }
    }
    el('tokens').replaceChildren(tokens.length ? table : make('p', 'No tokens issued.'));
  }
  async function load() {
    const state = await request({op:'state'});
    generation = state.generation; policyVersion = state.policy_version;
    for (const name of ['service','listen','tls_cert','tls_key','graphql_key_file']) endpoint.elements[name].value = state.endpoint[name];
    policy.elements.global.value = state.mode;
    el('domains').replaceChildren();
    for (const d of state.domains) {
      const line = document.createElement('p'), label = make('label', d + ' '), sel = document.createElement('select');
      sel.name = d;
      for (const [v,t] of [['inherit','Use global policy'],['read_only','Read only'],['read_write','Read and write']]) sel.add(new Option(t,v));
      sel.value = state.policy[d] || 'inherit';
      label.append(sel); line.append(label); el('domains').append(line);
    }
    issue.elements.actions.replaceChildren(...state.actions.map(id => new Option(id,id)));
    tokenTable(state.tokens);
    endpoint.querySelector('button').disabled = false;
    for (const form of [policy,issue]) form.querySelector('button').disabled = !state.state_available;
    el('status').textContent = (state.running ? 'Agent listening.' : 'Agent stopped.') +
      (state.state_available ? '' : ' Start the agent with its state storage mounted to manage access.');
  }
  async function act(data) {
    if (busy) return;
    busy = true;
    clearSecret();
    try {
      const result = await request(data);
      // Display the single-use response before refreshing so a failed reload
      // cannot cause an issued token to be lost.
      if (result.token) {
        el('secret').textContent = result.token;
        el('issued').hidden = false;
      }
      await load();
      el('status').textContent += ' Changes saved.';
    } catch (error) { el('status').textContent = error.message; }
    finally { busy = false; }
  }
  endpoint.onsubmit = e => { e.preventDefault(); act({op:'endpoint',expected:generation,...Object.fromEntries(new FormData(endpoint))}); };
  policy.onsubmit = e => {
    e.preventDefault();
    const {global,...domains} = Object.fromEntries(new FormData(policy));
    act({op:'policy',global,domains,policy_version:policyVersion});
  };
  issue.onsubmit = e => {
    e.preventDefault();
    const actions = Array.from(issue.elements.actions.selectedOptions, o => o.value);
    const targets = issue.elements.targets.value.split(/\r?\n/).map(s => s.trim()).filter(Boolean);
    act({op:'issue',label:issue.elements.label.value,actions,targets});
  };
  el('dismiss').onclick = clearSecret;
  window.addEventListener('pagehide', clearSecret);
  load().catch(error => { el('status').textContent = error.message; });
})();
