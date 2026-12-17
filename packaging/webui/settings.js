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
  let groups = [], templates = [], editing, available;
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
  function selected() {
    const checked = groups.filter(g => g.box.checked);
    return {groups: checked.map(g => g.id), actions: [...new Set(checked.flatMap(g => g.actions))]};
  }
  function showSelection() {
    const selection = selected();
    const preset = templates.find(t => t.groups.length === selection.groups.length && t.groups.every(id => selection.groups.includes(id)));
    issue.elements.template.value = preset ? preset.id : '';
    el('description').textContent = preset ? preset.description : '';
    el('selection').textContent = selection.actions.length ? selection.actions.length + ' distinct actions selected.' : 'Select at least one group.';
    el('targets').hidden = !issue.elements.restrict.checked;
    el('save').disabled = !available || !selection.actions.length || (!el('current').hidden && !issue.elements.replace.checked);
  }
  function selectGroups(ids) {
    for (const g of groups) {
      g.box.indeterminate = false;
      g.box.checked = ids.includes(g.id);
    }
    showSelection();
  }
  function groupPicker(state) {
    available = state.state_available;
    templates = state.token_templates;
    issue.elements.template.replaceChildren(new Option('Custom permissions', ''), ...templates.map(t => new Option(t.title, t.id)));
    const table = el('groups');
    table.replaceChildren();
    const rows = new Map();
    const badges = {read: 'Read', write: 'Write', exec: 'Exec'};
    const domains = new Set(state.permission_groups.map(g => g.domain));
    const sum = el('groups-summary');
    if (sum) sum.textContent = '(' + state.permission_groups.length + ' groups across ' + domains.size +
      ' domains — open to pick specific permissions, or use a template above)';
    groups = state.permission_groups.map(g => {
      if (!rows.has(g.domain)) {
        const row = table.insertRow();
        const heading = make('th', g.title.split(' — ')[0]);
        heading.scope = 'row';
        row.append(heading);
        rows.set(g.domain, row);
      }
      const label = make('label', ''), box = document.createElement('input');
      box.type = 'checkbox'; box.name = 'groups'; box.value = g.id;
      box.setAttribute('aria-label', g.title);
      box.onchange = showSelection;
      const badge = make('span', badges[g.effect] + ' (' + g.action_count + ')');
      badge.className = g.effect;
      label.title = g.id + '\n' + g.actions.join('\n');
      label.append(box, ' ', badge);
      rows.get(g.domain).insertCell().append(label);
      return {...g, box};
    });
    editGrants(null);
  }
  function targetText(targets) {
    if (!targets || (targets.length === 1 && targets[0] === '*')) return 'All';
    return targets.join(', ') || 'None';
  }
  // Never turn a union of distinct per-action scopes into one shared scope.
  function commonTargets(token) {
    if (!token.grants.length) return [];
    const first = token.grants[0].targets;
    const key = JSON.stringify(first);
    return token.grants.every(g => JSON.stringify(g.targets) === key) ? first : undefined;
  }
  function editGrants(token) {
    editing = token;
    issue.reset();
    el('heading').textContent = token ? 'Edit permissions: ' + (token.label || token.id) : 'Issue token';
    el('label').hidden = !!token;
    el('cancel').hidden = !token;
    el('save').textContent = token ? 'Save permissions' : 'Issue token';
    el('current').hidden = !token || !!token.groups;
    el('grants').replaceChildren();
    selectGroups(token?.groups || []);
    if (token && !token.groups) {
      const actions = new Set(token.grants.map(g => g.action));
      const reads = new Set(groups.find(g => g.id === '*:read').actions);
      for (const g of groups) {
        g.box.checked = g.actions.every(id => actions.has(id));
        // Partial grants are informative only. Read alone is not partial Write.
        g.box.indeterminate = !g.box.checked && g.domain !== '*' &&
          g.actions.some(id => actions.has(id) && (g.effect !== 'write' || !reads.has(id)));
      }
      const targets = commonTargets(token);
      if (targets?.length && !targets.includes('*')) {
        issue.elements.restrict.checked = true;
        issue.elements.targets.value = targets.join(', ');
      }
      el('current').querySelector('details').open = token.grants.length <= 10;
      for (const g of token.grants) el('grants').append(make('li', g.action + ': ' + targetText(g.targets)));
      showSelection();
    }
    if (token) issue.elements.template.focus();
  }
  function tokenTable(tokens) {
    const table = document.createElement('table');
    const head = table.createTHead().insertRow();
    for (const title of ['Token', 'Permissions', 'Allowed targets', 'Status', 'Manage']) head.append(make('th', title));
    const body = table.createTBody();
    for (const token of tokens) {
      const row = body.insertRow();
      const permissions = token.groups || token.actions;
      const targets = commonTargets(token);
      // Long action lists are unreadable in a table cell; show a count and let
      // the row tooltip carry the full list (a 387-char cell used to stretch
      // the table to 13814px).
      let permissionsText;
      if (!permissions) permissionsText = 'All';
      else if (permissions.length > 4) permissionsText = permissions.length + ' permissions';
      else permissionsText = permissions.join(', ') || 'None';

      const nameCell = row.insertCell();
      const name = token.label ? make('span', token.label) : make('span', token.id);
      if (!token.label) name.className = 'uc-id';
      if (token.label) {
        name.title = token.id;
        nameCell.append(name, document.createElement('br'), Object.assign(make('span', token.id), {className: 'uc-id'}));
      } else {
        nameCell.append(name);
      }
      row.insertCell().textContent = permissionsText;
      row.insertCell().textContent = targets === undefined ? 'See individual grants' : targetText(targets);
      const statusCell = row.insertCell();
      const badge = make('span', token.revoked ? 'Revoked' : 'Active');
      badge.className = 'uc-badge ' + (token.revoked ? 'revoked' : 'active');
      statusCell.append(badge);
      row.cells[1].title = permissions ? permissions.join(', ') : 'All';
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
    // The policy list stays collapsed; its summary carries the current state.
    const pol = el('policy-summary');
    if (pol) {
      const writes = (state.domains || []).filter(d => state.policy[d] === 'read_write');
      pol.textContent = '— global ' + state.mode.replace('_', ' ') +
        (writes.length ? ', write enabled: ' + writes.join(', ') : ', no domain writable');
    }
    el('domains').replaceChildren();
    for (const d of state.domains) {
      const line = document.createElement('p'), label = make('label', d + ' '), sel = document.createElement('select');
      sel.name = d;
      for (const [v,t] of [['inherit','Use global policy'],['read_only','Read only'],['read_write','Read and write']]) sel.add(new Option(t,v));
      sel.value = state.policy[d] || 'inherit';
      label.append(sel); line.append(label); el('domains').append(line);
    }
    groupPicker(state);
    tokenTable(state.tokens);
    endpoint.querySelector('button').disabled = false;
    policy.querySelector('button').disabled = !state.state_available;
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
  issue.elements.template.onchange = e => selectGroups(templates.find(t => t.id === e.target.value)?.groups || []);
  issue.elements.restrict.onchange = showSelection;
  issue.elements.replace.onchange = showSelection;
  el('cancel').onclick = () => editGrants(null);
  issue.onsubmit = e => {
    e.preventDefault();
    if (el('save').disabled) return;
    const selection = selected();
    const keys = issue.elements.restrict.checked ? issue.elements.targets.value.trim() : '';
    const permissions = keys ? {actions: selection.actions, targets: keys.split(',').map(s => s.trim())} : {groups: selection.groups};
    const op = editing ? {op:'update', id:editing.id} : {op:'issue', label:issue.elements.label.value};
    act({...op, ...permissions});
  };
  el('dismiss').onclick = clearSecret;
  window.addEventListener('pagehide', clearSecret);
  load().catch(error => { el('status').textContent = error.message; });
})();
