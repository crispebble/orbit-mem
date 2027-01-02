// 기억 화면의 스크립트. 서버는 늘 화면 전체를 만들고, 여기서는 그 가운데 필요한 부분(data-part)만 꺼내 바꿔 끼운다.
// 스크립트가 없거나 멈춰도 링크와 폼은 그대로 움직인다.
//
// 지키는 것:
//   - 받은 화면은 parse 한 곳에서 읽고 노드를 옮긴다. 글을 HTML로 넣지 않고, 사람이 읽는 글은 #words에서 읽는다.
//   - 서버에 묻는 길은 ask 하나다. 로그인이 끝났으면 로그인 화면으로, 계정이 다르면 새 화면으로 옮긴다.
//   - 부분마다 마지막에 물은 답을 끼운다. 한 부분이 밀려도 나머지는 끼우고, 밀린 부분에 딸린 일(주소, 이력)만 건너뛴다.
//     바라는 부분이 하나라도 없는 답은 아무것도 바꾸지 않고 알림만 보인다. 쓰기의 알림은 늘 보인다.
//   - 가라앉은 화면은 그 주소를 새로 연 것과 같다. 누른 쪽은 답을 끼우고 주소를 정할 뿐이고, 겹친 답의 뒤처리는 mend 한 곳이
//     한다. 새 요청이 도는 요청의 일을 다 하지 않거나 쓰기와 겹쳤으면, 모두 끝난 뒤 지금 이력의 화면을 한 번 다시 받는다.
//     겹치지 않으면 다시 받지 않는다.
//   - 찾은 말은 주소와 history.state에 두지 않는다. history.state는 key와 그래프 화면의 at(기억 id)뿐이고,
//     나머지는 계정 표시로 시작하는 sessionStorage의 칸에 있다.
//   - data-resend 폼(찾기)만 저장해 두었다가 다시 보낸다. 기억을 바꾸는 폼은 저절로 다시 나가지 않는다.
(() => {
  'use strict';
  const frame = document.querySelector('.frame');
  if (!frame) return;
  const mark = frame.dataset.account;

  const part = (name) => document.querySelector(`[data-part="${name}"]`);
  const cols = () => document.querySelector('.cols.mem');
  const scroller = (name) => document.querySelector(`[data-scroll="${name}"]`);
  const path = () => location.pathname + location.search;
  const narrow = () => matchMedia('(max-width: 767px)').matches;
  const seen = (e) => !!e && e.getClientRects().length > 0 && getComputedStyle(e).visibility !== 'hidden' && !e.closest('details:not([open]) > :not(summary)');
  const parse = (html) => new DOMParser().parseFromString(html, 'text/html');
  let leaving = false; // 이 화면을 떠나는 중이다: 끊긴 요청을 실패라고 알리지 않는다
  const leave = (url) => { leaving = true; location.assign(url); };

  /* ── 알림 ── */

  const flying = new Set(); // 답을 기다리는, 부분을 바꾸는 요청

  // 지금 도는 요청의 답은 알림을 바꾸지 못한다: 그 답이 오기 전에 보인 쓰기의 알림과 실패가 남는다
  const keepNotice = () => { for (const t of flying) t.quiet = true; };
  const calm = () => document.getElementById('failed')?.remove();

  // key는 #words의 어느 글인가다: 'failed'는 바뀐 것이 없고, 'unsure'는 쓰기의 답을 받지 못해 됐는지 알 수 없고,
  // 'unlisted'는 쓰기는 됐는데 찾던 목록만 다시 읽지 못했다
  function tell(key = 'failed') {
    keepNotice();
    calm();
    // 알림은 서랍 뒤의 화면에 있다: 열려 있으면 가려지고, inert라 읽히지도 않는다
    if (drawerOpen()) drawer(false, menu.contains(document.activeElement));
    const box = part('notice');
    if (!box) return;
    const note = document.createElement('div'), inner = document.createElement('div'), text = document.createElement('p');
    note.id = 'failed';
    note.className = 'notice warn';
    note.setAttribute('role', 'status');
    text.textContent = document.getElementById('words')?.dataset[key] ?? '';
    inner.append(text);
    note.append(inner);
    box.append(note);
    note.scrollIntoView({ block: 'center' }); // 가장 가까운 자리는 좁은 화면의 머리 줄 밑이다
  }

  /* ── 서버에 묻기 ── */

  // 더 할 일이 없으면(204, 로그인으로 옮김, 새 것에 밀려 끊음) null, 닿지 않았으면 상태 번호 0이다
  async function ask(url, body, signal) {
    try {
      const res = await fetch(url, { method: body ? 'POST' : 'GET', body, signal, headers: { 'Orbit-Script': '1' } });
      if (res.status === 401) leave('/login?notice=ended&next=' + encodeURIComponent(path()));
      return res.status === 204 || leaving ? null : res;
    } catch {
      return signal?.aborted || leaving ? null : { status: 0 };
    }
  }

  // 화면을 받는다: { doc, res }, { failed }, null
  async function page(url, body, signal) {
    const res = await ask(url, body, signal);
    if (!res) return null;
    // refused는 서버가 청을 받아들이지 않았다고 말한 답이다: 아무것도 바뀌지 않은 것이 분명하다
    const failed = { failed: true, refused: res.status >= 400 && res.status < 500 };
    // 문 앞의 거절(403, 413, 503)은 틀이 없는 화면일 수 있어 상태 번호로 가른다
    if ([0, 403, 413, 503].includes(res.status)) return failed;
    let doc;
    try {
      doc = parse(await res.text());
    } catch {
      return signal?.aborted || leaving ? null : failed;
    }
    const theirs = doc.querySelector('.frame')?.dataset.account;
    if (theirs && theirs !== mark) {
      leave(body ? path() : url);
      return null;
    }
    return theirs && (res.status === 200 || res.status === 409) ? { doc, res } : failed;
  }

  /**
   * Fetches the page at url and gives its element whose data-part is name, for the caller to read or move. The
   * element belongs to the fetched document, not to the one on screen. A login that ended or another account moves
   * the whole page and gives null. A failure, and a page without that part, is said in the notice part and gives null;
   * the menu drawer closes when it would cover that notice. A success takes the notice away.
   * @param {string} url
   * @param {string} name
   * @returns {Promise<Element|null>}
   */
  async function load(url, name) {
    const got = await page(url);
    if (!got) return null;
    const found = got.doc?.querySelector(`[data-part="${name}"]`);
    if (found) calm(); else tell();
    return found ?? null;
  }

  /**
   * Asks the server for data: a POST with form as the body when there is one, else a GET. The answer must carry the
   * account of the page in Orbit-Account. A login that ended or another account moves the whole page. A failure is
   * said in the notice part, closing the menu drawer that would cover it; a success takes that notice away.
   * @param {string} url
   * @param {URLSearchParams=} form
   * @param {boolean=} quiet leave the notice part as it is: a failure is not said there
   * @returns {Promise<any>} the JSON of the answer; null for a 204, for a failure and when the whole page moves
   */
  async function json(url, form, quiet) {
    const res = await ask(url, form);
    if (!res) return null;
    const theirs = res.headers?.get('Orbit-Account');
    if (theirs && theirs !== mark) {
      leave(path());
      return null;
    }
    if (res.ok && theirs) {
      try {
        const data = await res.json();
        if (!quiet) calm();
        return data;
      } catch { /* 아래에서 알린다 */ }
    }
    if (!leaving && !quiet) tell();
    return null;
  }

  window.orbitMem = Object.freeze({ load, json });

  /* ── 바꿔 끼우기 ── */

  // el의 data-swap이 가리키는 자리. 하나라도 이 화면에 없으면 null이고 브라우저의 보통 이동이다
  const swapParts = (el) => {
    const names = el.dataset.swap?.split(' ').filter(Boolean);
    return names?.length && names.every(part) ? names : null;
  };

  const latest = new Map(); // 부분 → 마지막에 물은 것
  let crossed = false;      // 겹침이 있었다: 도는 요청이 모두 끝나면 mend가 맞춘다
  function take(parts, writes) {
    const ticket = { parts, writes, stop: new AbortController() };
    // 새 요청이 하지 않는 부분이 있는 답은 반만 끼우거나 버린다. 쓰기는 서버를 바꾸므로 무엇과 겹쳐도 그렇다
    for (const old of flying) crossed ||= writes || old.writes || !old.parts.every((p) => parts.includes(p));
    for (const name of parts) {
      const old = latest.get(name);
      latest.set(name, ticket);
      if (old && old.parts.every((p) => latest.get(p) !== old)) old.stop.abort();
    }
    ticket.opened = latest.get('memory'); // 뒤에 바뀌면 이 요청보다 뒤에 연 기억이 있다
    flying.add(ticket);
    return ticket;
  }

  // 0.3초를 넘기면 기다리는 칸에 표시한다. 바꿀 칸이 안 보이면(좁은 화면) 누른 칸에 한다
  const waiting = new Map(); // 칸 → 기다리는 요청 수
  function busy(parts, from) {
    let marked = [];
    const timer = setTimeout(() => {
      marked = parts.filter((p) => p === 'list' || p === 'memory').map(part).filter(seen);
      if (!marked.length) marked = [(from?.isConnected && from.closest('.mem > .col')) || part('list')].filter(Boolean);
      for (const el of marked) {
        waiting.set(el, (waiting.get(el) ?? 0) + 1);
        el.setAttribute('aria-busy', 'true');
      }
    }, 300);
    return () => {
      clearTimeout(timer);
      for (const el of marked) {
        waiting.set(el, waiting.get(el) - 1);
        if (!waiting.get(el)) el.removeAttribute('aria-busy');
      }
    };
  }

  // 부분을 바꿀 답을 받는다. 그사이 새로 물은 부분은 빼고 남은 것(got.parts)을 끼우며, 빠진 부분에 딸린 일은 부른 쪽이
  // 건너뛴다. 쓰기(writes)는 다 밀려도 알림과 실패를 보인다
  async function swap(parts, from, fetcher, writes) {
    const ticket = take(parts, writes), done = busy(parts, from);
    try {
      const got = await fetcher(ticket.stop.signal, ticket);
      if (!got) return null;
      const mine = parts.filter((p) => p !== 'notice' && latest.get(p) === ticket);
      if (!mine.length && !writes) return null;
      if (got.failed || parts.some((p) => !got.doc.querySelector(`[data-part="${p}"]`))) {
        tell(writes && !got.refused ? 'unsure' : 'failed');
        return null;
      }
      const notice = parts.includes('notice') && (writes || (latest.get('notice') === ticket && !ticket.quiet));
      return Object.assign(got, { parts: notice ? [...mine, 'notice'] : mine, ticket, writes });
    } finally {
      done();
      flying.delete(ticket);
      setTimeout(mend); // 부른 쪽이 답을 끼우고 주소를 정한 뒤다
    }
  }

  // 화면의 답(screen)에 찾던 목록(form)을 끼워 준다. 서버의 화면은 처음 목록이라, 합친 뒤에 한 번에 바꾼다.
  // first는 합치기 전의 첫 줄(기억 칸의 기억)이다
  async function pageWithSearch(screen, form) {
    const [asked, found] = await Promise.all([screen, form ? page('/memories', new URLSearchParams(form)) : undefined]);
    if (!asked?.doc) return asked;
    asked.first = firstRow(asked.doc);
    if (form) {
      if (!found?.doc) return found;
      const list = found.doc.querySelector('[data-part="list"]');
      if (!list) return { failed: true };
      const notice = asked.doc.querySelector('[data-part="notice"]'); // 알림은 목록 안에 있다: 화면의 답의 것을 둔다
      asked.doc.querySelector('[data-part="list"]')?.replaceWith(list);
      // 새로 열 때처럼 두 칸을 감싼 것의 모양도 찾기의 답의 것이다
      asked.doc.querySelector('.cols.mem')?.setAttribute('class', found.doc.querySelector('.cols.mem')?.className ?? '');
      if (notice) list.querySelector('[data-part="notice"]')?.replaceWith(notice);
    }
    return asked;
  }

  const childToward = (root, node) => {
    while (node && node.parentNode !== root) node = node.parentNode;
    return node;
  };

  // old의 자식을 neu의 것으로 바꾸되, keep의 앞쪽 노드와 그 조상은 문서에서 빼지 않는다. 치는 칸을 빼면 한글을 짜던
  // 것이 끊기고, aria-live 칸을 빼면 새 알림을 읽어 주지 않는다
  function graft(old, neu, keep) {
    const stay = new Map(); // neu의 자식 → 남길 old의 자식
    for (const [a, b] of keep) {
      const o = childToward(old, a), n = childToward(neu, b);
      if (o && n && o.nodeName === n.nodeName) stay.set(n, o);
    }
    const kept = new Set(stay.values());
    for (const child of [...old.childNodes]) if (!kept.has(child)) child.remove();
    let next = old.firstChild;
    for (const n of [...neu.childNodes]) {
      const o = stay.get(n);
      if (!o) {
        old.insertBefore(n, next);
        continue;
      }
      next = o.nextSibling;
      if (keep.some(([a]) => a === o)) continue;
      for (const { name } of [...o.attributes]) if (!n.hasAttribute(name)) o.removeAttribute(name);
      for (const { name, value } of n.attributes) o.setAttribute(name, value);
      graft(o, n, keep);
    }
  }

  /* ── 쓰기의 말 ── */

  // 알림과 거절의 단추 가운데 폼이 떨어진 것(목록의 것은 찾기 폼 안이라 폼이 겹칠 수 없다)의 폼은 부분이 바뀌면 함께
  // 사라진다. 말이 남아 있는 동안에는 폼을 여기에 둔다
  const held = document.createElement('div');
  held.hidden = true;
  frame.append(held);

  // 기억 칸의 알림이나 거절
  const saidIn = (column) => column?.querySelector('.toast, .sheet > .mnote[role="alert"]');

  // 기억 칸을 끼우지 않는 쓰기의 답(그사이 다른 기억을 열었다)의 말은 알림 자리로 옮긴다. 알림 자리는 찾기 폼 안이라
  // 말에 든 폼은 떼어 단추와 잇는다
  function moved(said) {
    for (const form of said.querySelectorAll('form')) {
      const button = form.querySelector('button');
      form.id = 'w-' + button.id;
      form.hidden = true;
      button.setAttribute('form', form.id);
      form.before(button);
      held.append(form);
    }
    return said;
  }

  // 받은 답을 끼운다. url은 끼운 뒤의 주소다: 기억 하나의 주소에서는 목록만 바뀌어도 창 제목과 보이는 칸은 기억의 것이다
  function place(got, url) {
    const { doc, parts, ticket } = got;
    const theirs = (name) => doc.querySelector(`[data-part="${name}"]`);
    const list = parts.includes('list'), memory = parts.includes('memory');
    const next = doc.querySelector('.cols.mem');
    if ((list || memory) && cols() && next) {
      cols().className = next.className;
      show(oneMemory(url) ? 'memory' : 'list'); // 좁은 화면이 보이는 칸은 주소를 따른다
    }
    if (parts.includes('nav')) part('nav').replaceChildren(...theirs('nav').childNodes);
    // 알림은 목록 안에 있다: 목록을 바꾼 뒤에 넣는다
    const notice = parts.includes('notice') ? theirs('notice') : part('notice');
    const notes = notice && (list || parts.includes('notice')) ? [...notice.childNodes] : null;
    // 옮기기 전에 모은다: 알림의 단추(새로 끼울 것, 아니면 남는 것)가 쓰는 폼, 그리고 끼우지 않는 기억 칸의 말
    const forms = [...(notes ?? notice?.childNodes ?? [])].flatMap((n) => [...(n.querySelectorAll?.('button[form]') ?? [])])
      .map((b) => b.ownerDocument.getElementById(b.getAttribute('form'))).filter(Boolean);
    const said = got.writes && !memory && saidIn(theirs('memory'));
    held.replaceChildren();
    if (notes && said) notes.push(moved(said));
    if (list) {
      const old = part('list'), neu = theirs('list'), typed = document.activeElement;
      const keep = [[old.querySelector('.live'), neu.querySelector('.live')]];
      if (typed?.type === 'search' && old.contains(typed)) keep.push([typed, neu.querySelector('#' + CSS.escape(typed.id))]);
      // 초점이 있던 줄을 빼면 브라우저가 그 자리에서 배치를 다시 해 스크롤을 자른다: 넘긴 자리를 되돌린다
      const top = scroller('list')?.scrollTop, y = scrollY;
      // 펼쳐 둔 「나머지」는 쓰기의 답에서도 그대로다. 서버는 누른 줄이 접힌 것만 안다
      const unfolded = new Set(got.writes ? [...old.querySelectorAll('details.rest[open] [data-changes]')].map((li) => li.dataset.changes) : []);
      graft(old, neu, keep.filter(([a, b]) => a && b));
      for (const d of old.querySelectorAll('details.rest')) {
        if ([...d.querySelectorAll('[data-changes]')].some((li) => unfolded.has(li.dataset.changes))) d.open = true;
      }
      // 남긴 칸의 글도 목록을 따른다(뒤로 가기, 다른 목록). 물은 뒤에 친 글과, 그 칸의 찾기의 답에서는 칸의 글이 맞다
      const [box, sent] = keep[1] ?? [];
      if (box && sent && !got.searched && !ticket.typed) box.value = sent.value;
      if (scroller('list')) scroller('list').scrollTop = top;
      window.scrollTo(0, y);
    }
    if (memory) part('memory').replaceChildren(...theirs('memory').childNodes);
    if (notes) part('notice')?.replaceChildren(...notes);
    for (const form of forms) if (!document.getElementById(form.id)) held.append(form);
    if (got.writes) keepNotice();
    if (memory || (list && !oneMemory(url))) document.title = doc.title;
    tidy();
  }

  /* ── 화면의 상태 ── */

  let entry = { key: history.state?.key, form: null, depth: 0 }; // 지금 이력: 목록의 찾기 폼, 목록까지 돌아갈 걸음
  let settled = true;  // 화면이 이 이력의 것인가. 돌아온 화면을 받는 동안에는 자리를 적지 않는다
  let filtered = null; // 화면의 목록을 만든 찾기 폼
  let shown = '';      // 기억 칸에 있는 기억의 주소
  let at = path();

  const showing = () => (cols()?.classList.contains('show-memory') ? 'memory' : 'list');
  const show = (which) => {
    cols()?.classList.toggle('show-memory', which === 'memory');
    cols()?.classList.toggle('show-list', which !== 'memory');
  };

  const oneMemory = (url) => /^\/memories\/[^?]|^\/changes\/[^/?]+\/|^\/changes\?(.*&)?split=/.test(url);
  // 기억의 주소를 화면의 목록 주소에 맞춘다: 거르기(in, type)는 목록의 것이고 길과 split은 기억의 것이다. 모든 기억의 목록에
  // 놓이는 바뀐 것의 기억은 모든 기억의 주소가 된다: 바뀐 것의 주소에 찾은 목록이 남으면 사이드바와 목록이 어긋난다
  function onList(list, memory) {
    const of = new URL(list, location.origin), to = new URL(memory, location.origin), split = to.searchParams.get('split');
    of.searchParams.delete('split');
    if (of.pathname.startsWith('/memories') && to.pathname.startsWith('/changes')) {
      return '/memories/' + (split ?? to.pathname.split('/').pop()) + of.search;
    }
    if (split) of.searchParams.set('split', split);
    return to.pathname + of.search;
  }
  // ticket을 보낼 때의 주소가 then이다: 그 뒤에 연 기억이 이미 화면에 있다
  const openedSince = (ticket, then) => latest.get('memory') !== ticket.opened && path() !== then && oneMemory(path());
  // 기억 칸의 기억: 주소가 기억 하나면 그것이고, 목록만 열었으면 첫 줄의 것이다
  const firstRow = (root) => root.querySelector('[data-part="list"] li.first > a.open')?.getAttribute('href') ?? '';
  const inColumn = () => (oneMemory(path()) ? path() : firstRow(document));

  // 방금 한 일의 말(done과 그것에 딸린 것)은 주소에 남기지 않는다: 새로 고치거나 뒤로 와서 다시 나오지 않는다
  function withoutDone(url) {
    const to = new URL(url, location.origin);
    if (!to.searchParams.has('done')) return url;
    for (const k of ['done', 'at', 'all', 'again', 't', 'wrote', 'of', 'upto', 'v']) to.searchParams.delete(k);
    return to.pathname + to.search;
  }

  function find(rows, url) {
    if (!url) return -1;
    const to = new URL(url, location.origin);
    const exact = rows.findIndex((a) => a.pathname === to.pathname && a.search === to.search);
    if (exact >= 0) return exact;
    // ?in이나 ?type이 달라도 같은 기억이다
    const split = to.searchParams.get('split'), id = split ?? to.pathname.split('/').pop();
    return rows.findIndex((a) => (a.id.startsWith('row-') ? a.id === 'row-' + id : a.id.startsWith('split-') ? a.id === 'split-' + id : !split && a.pathname === to.pathname));
  }

  function markRow() {
    const rows = [...(part('list')?.querySelectorAll('li.row > a.open') ?? [])];
    const here = rows[find(rows, shown)], open = showing() === 'memory';
    for (const a of rows) {
      a.parentElement.classList.toggle('on', a === here && open);
      a.parentElement.classList.toggle('first', a === here && !open);
      if (a === here && open) a.setAttribute('aria-current', 'true'); else a.removeAttribute('aria-current');
    }
  }

  // 서버의 답은 처음 목록을 기준으로 센다: 「N / M」과 앞뒤를 화면의 목록에서 다시 센다
  function recount() {
    const detail = part('memory'), list = part('list'), where = detail?.querySelector('#at');
    if (!where || !list) return;
    const urls = new Set();
    const rows = [...list.querySelectorAll('a[id^="row-"], a[id^="ch-"], a[id^="split-"]')]
      .filter((a) => !urls.has(a.getAttribute('href')) && urls.add(a.getAttribute('href')));
    const n = find(rows, shown);
    // 모든 기억은 아직 펴지 않은 줄도 센다. 바뀐 것의 제목 옆 수는 다른 수다
    const total = (rows[0]?.id.startsWith('row-') && parseInt(list.querySelector('#list-count')?.textContent, 10)) || rows.length;
    const { ties } = document.getElementById('words')?.dataset ?? {};
    where.textContent = n >= 0 ? `${n + 1} / ${total}` : detail.querySelector('.ties') ? ties : '';
    arrow(detail, 'prev', rows[n - 1], n >= 0);
    arrow(detail, 'next', n >= 0 ? rows[n + 1] : undefined, n >= 0);
  }

  function arrow(detail, id, row, listed) {
    const old = detail.querySelector('#' + id);
    const el = document.createElement(row ? 'a' : 'span');
    el.id = id;
    el.className = row ? 'ic' : 'ic off';
    if (row) {
      const label = document.getElementById('words').dataset[id];
      for (const [k, v] of Object.entries({ href: row.getAttribute('href'), 'data-swap': 'memory notice', 'aria-label': label, title: label })) el.setAttribute(k, v);
    } else {
      el.setAttribute('aria-hidden', 'true');
      el.hidden = !listed;
    }
    el.append(...old.childNodes);
    old.replaceWith(el);
  }

  /* ── 탭에 두는 것 ── */

  const memo = new Map(); // sessionStorage를 못 쓰는 브라우저도 이 문서 안에서는 돌아온다
  const storage = (() => { try { return window.sessionStorage; } catch { return null; } })();
  let forgotten = false; // 로그아웃했다: 더 적지 않는다
  const read = (key) => { try { return memo.get(key) ?? JSON.parse(storage.getItem(mark + ':' + key)); } catch { return null; } };
  function write(key, value) {
    memo.set(key, value);
    try { storage.setItem(mark + ':' + key, JSON.stringify(value)); } catch { /* 찼거나 못 쓴다 */ }
  }
  // mine이면 이 계정의 것을, 아니면 다른 계정이 이 탭에 남긴 것을 지운다
  function wipe(mine) {
    if (mine) memo.clear();
    try {
      for (const k of Object.keys(storage)) if (/^[0-9a-f]{12}:/.test(k) && k.startsWith(mark + ':') === mine) storage.removeItem(k);
    } catch { /* 못 쓴다 */ }
  }

  const positions = () => ({
    y: scrollY, list: scroller('list')?.scrollTop ?? 0, memory: scroller('memory')?.scrollTop ?? 0,
    open: [...document.querySelectorAll('details.rest')].map((d) => d.open),
  });
  function scrollBack(p) {
    document.querySelectorAll('details.rest').forEach((d, i) => { d.open = p.open?.[i] ?? d.open; });
    if (scroller('list')) scroller('list').scrollTop = p.list ?? 0;
    if (scroller('memory')) scroller('memory').scrollTop = p.memory ?? 0;
    window.scrollTo(0, p.y ?? 0);
  }
  const snapshot = () => ({ ...entry, ...positions() });
  const save = () => { if (settled && !forgotten) write(entry.key, snapshot()); };

  const newKey = () => Math.random().toString(36).slice(2, 10);
  function replace(url) {
    history.replaceState({ key: entry.key }, '', url);
    at = path();
  }
  function push(url, depth) {
    entry = { key: newKey(), form: entry.form, depth };
    history.pushState({ key: entry.key }, '', url);
    at = path();
  }

  /* ── 초점 ── */

  const heading = (parts) => document.getElementById(!parts.includes('list') || (showing() === 'memory' && narrow()) ? 'memory-title' : 'list-title');

  // 바꾸기 전에 부르고, 돌려받은 것을 바꾼 뒤에 부른다. 초점이 있던 것이 사라졌거나 안 보이면 같은 id, 없으면 그 부분의 제목이다
  function keepFocus(parts) {
    const node = document.activeElement, id = node?.id;
    return () => {
      if (!node || node === document.body || (node.isConnected && seen(node))) return;
      let to = id && document.getElementById(id);
      if (to && !seen(to)) to = to.closest('details')?.querySelector(':scope > summary'); // 닫힌 거르기 안의 단추
      if (!to || !seen(to) || !to.matches('a[href], button, input, summary, [tabindex]')) to = heading(parts);
      to?.focus({ preventScroll: true });
    };
  }

  /* ── 링크와 폼 ── */

  let typing = 0; // 치기를 멈추기를 기다리는 찾기
  const hush = () => { clearTimeout(typing); typing = 0; };
  const sending = new Set(); // 답을 기다리는 쓰기 폼

  async function follow(a, parts) {
    const back = a.classList.contains('back');
    if (back && entry.depth > 0) {
      history.go(-entry.depth);
      return;
    }
    const opening = !parts.includes('list');
    if (!opening) hush();
    const url = a.pathname + a.search, base = path();
    const again = back ? entry.form : null; // 「목록으로」는 찾던 목록으로 간다
    const got = await swap(parts, a, (signal) => (again ? page('/memories', new URLSearchParams(again), signal) : page(url, null, signal)));
    if (!got) return;
    const has = (p) => got.parts.includes(p);
    // 주소는 누른 차례를 따른다. 누른 뒤에 목록이 바뀌었으면 연 기억을 지금 목록에 놓고, 이 목록보다 뒤에 연 기억이
    // 있으면 그 기억을 이 목록에 놓는다
    const stale = opening && path() !== base;
    const behind = !opening && openedSince(got.ticket, base);
    const to = stale ? onList(path(), url) : behind ? onList(url, path()) : url;
    const depth = !opening ? 0 : !oneMemory(path()) ? 1 : entry.depth && entry.depth + 1;
    const refocus = keepFocus(got.parts), fromDrawer = drawerOpen() && part('nav').contains(a);
    save();
    place(got, opening || has('list') ? to : path());
    if (!opening && has('list')) entry.form = filtered = again;
    if (behind && has('list')) {
      // 이력에는 누른 차례대로 둔다: 지금 칸을 목록의 것으로 바꾸고 기억을 그 위에 다시 쌓는다
      entry = { key: entry.key, form: entry.form, depth: 0 };
      write(entry.key, { ...entry, y: 0, list: 0, memory: 0, open: [] });
      replace(url);
      push(to, 1);
    } else if (opening || has('list')) {
      if (to !== path()) push(to, depth); else replace(to);
    }
    if (has('memory')) shown = inColumn();
    if (fromDrawer) drawer(false, false);
    markRow();
    if (filtered || !has('memory')) recount();
    if (!opening && !behind && has('list') && scroller('list')) scroller('list').scrollTop = 0;
    if (narrow() && !behind) window.scrollTo(0, 0);
    if (fromDrawer) heading(got.parts)?.focus({ preventScroll: true }); else refocus();
    settled = true;
    save();
  }

  // 주소의 목록: 모든 기억인지 바뀐 것인지와 거르기다
  const listOf = (url) => {
    const to = new URL(url, location.origin);
    return JSON.stringify([to.pathname.split('/')[1], ...['in', 'type', 'from'].map((k) => to.searchParams.get(k))]);
  };

  // 쓰기 폼의 돌아올 곳(back)은 그 단추를 만든 때의 주소다. 스크립트는 단추를 두고 다른 부분만 바꾸므로(기억 열기, 거르기),
  // 그 뒤에 연 기억과 목록이 남게 지금 주소로 바꾼다. 기억 칸의 단추는 칸의 기억(shown)을 지금 목록에 놓은 주소다:
  // 뒤로 간 기억의 답이 실패했거나 아직이면 주소의 기억은 칸의 것이 아니고, 거른 뒤에도 만든 때의 back은 기억의 것이다.
  // 목록 주소의 첫 줄을 보이는 칸은 back도 목록이라 목록에 남는다. 알림의 단추는 그 누름이 다룬 줄을 back의 거르기로 고르므로 목록이
  // 다르면 바꾸지 않고 true를 돌려준다: 그 답의 화면은 지금 것이 아니다. 두 글의 단추는 서버가 정한 목록으로 간다
  function backHere(body, button, base) {
    const back = body.get('back');
    if (!back || button?.closest('.two')) return false;
    const told = !!part('notice')?.contains(button), same = listOf(back) === listOf(base);
    if (told && !same) return true;
    const section = (url) => new URL(url, location.origin).pathname.split('/')[1];
    if (section(back) !== section(base)) return false;
    if (part('memory')?.contains(button) && (oneMemory(base) || oneMemory(back))) body.set('back', onList(base, shown));
    else if (oneMemory(base) || (!told && !oneMemory(back))) body.set('back', base);
    return false;
  }

  // typed는 치는 동안의 찾기다: 낱말이 맞는 것부터 본다(near를 비운다)
  async function send(form, button, typed) {
    const parts = swapParts(form);
    if (!parts) return;
    const search = form.hasAttribute('data-resend');
    if (search) hush(); else if (sending.has(form)) return; // 같은 쓰기를 겹쳐 보내지 않는다
    const body = new URLSearchParams(new FormData(form)), base = path();
    const away = !search && backHere(body, button, base);
    // 찾는 적용 대상은 주소의 것이다: 뒤로 간 직후의 화면은 아직 떠난 자리의 것이다
    if (search) body.set('in', new URLSearchParams(location.search).get('in') ?? '');
    if (typed) body.set('near', '');
    if (button?.name) {
      body.append(button.name, button.value);
      // 누른 값을 칸에도 적는다: 답이 오기 전에 친 글로 다시 찾아도 고른 거르기가 남는다
      const field = search && form.querySelector(`input[name="${CSS.escape(button.name)}"]`);
      if (field) field.value = button.value;
    }
    const action = button?.getAttribute('formaction') ?? form.getAttribute('action') ?? path();
    sending.add(form);
    // 쓰기는 끊지 않는다: 끊어도 서버는 이미 바꿨을 수 있다
    const got = await swap(parts, button ?? form, async (signal, ticket) => {
      if (search) return page(action, body, signal);
      const written = await page(action, body);
      // 쓰기의 답의 목록은 처음 것이라 찾던 목록이면 다시 찾는다. 그사이 새로 물은 목록이 있으면 찾지 않는다: 옛 말의
      // 찾기가 서버의 차례표에서 새 찾기를 밀어낸다
      if (!written?.doc || !entry.form || latest.get('list') !== ticket) return written;
      const merged = await pageWithSearch(written, entry.form);
      return merged?.doc ? merged : { ...written, unlisted: true }; // 다시 찾지 못해도 쓰기의 결과는 보인다
    }, !search);
    sending.delete(form);
    if (!got) return;
    got.searched = search;
    if (got.unlisted) got.parts = got.parts.filter((p) => p !== 'list');
    // 알림의 단추는 그 말을 낸 화면의 것이다. 그 뒤에 다른 곳을 보고 있으면 답의 말만 끼우고 지금 화면을 다시 받는다
    if (away) {
      got.parts = got.parts.filter((p) => p === 'nav' || p === 'notice');
      crossed = true;
    }
    // 목록에서 누르고 답 전에 다른 곳으로 갔으면 기억 칸은 간 곳의 것이다: 쓰기의 말만 알림 자리로 온다
    const left = !search && path() !== base;
    if (left && !oneMemory(base)) got.parts = got.parts.filter((p) => p !== 'memory');
    const has = (p) => got.parts.includes(p);
    const refocus = keepFocus(got.parts);
    // 답의 화면의 주소: 성공은 303이 간 곳이고, 거절은 머리글이 알려 준다(막은 기억을 연 화면일 수 있다)
    const told = got.res.status === 409 ? got.res.headers.get('Content-Location') : null;
    const there = got.res.redirected ? new URL(got.res.url) : told ? new URL(told, location.origin) : null;
    const under = location.pathname === action || location.pathname.startsWith(action + '/');
    let to = search && !under ? action : path();
    // 그사이 다른 곳으로 갔으면 간 곳의 주소가 남는다. 답의 화면이 기억의 것이면 그 기억을 지금 목록에 놓는다
    if (there && !left) to = there.pathname + there.search;
    else if (there && oneMemory(there.pathname + there.search)) to = onList(path(), there.pathname + there.search);
    to = withoutDone(to);
    // 서버가 목록을 보이는 답(정리가 끝난 두 글)의 주소는 기억의 것이 아니다
    if (!search && there && got.doc.querySelector('.cols.mem.show-list')) {
      const list = new URL(to, location.origin);
      list.searchParams.delete('split');
      to = list.pathname + list.search;
    }
    // 주소는 기억 칸을 바꾸는 쓰기면 기억에, 아니면 목록에 딸린다: 밀렸으면 새로 물은 쪽이 정한다
    const mine = has(!search && parts.includes('memory') ? 'memory' : 'list');
    const elsewhere = openedSince(got.ticket, base); // 찾는 동안 연 기억이 있다
    save();
    // 목록에서 누른 것이 기억을 열었으면(막은 기억) 이력에 쌓는다: 뒤로 가면 그 목록이다
    const opened = mine && !search && !left && !oneMemory(path()) && oneMemory(to);
    place(got, mine ? to : path());
    // 바뀐 것에서 처음 찾으면 이력에 쌓는다: 뒤로 가면 바뀐 것이다. 이어지는 찾기는 모든 기억의 주소라 바꿔 간다
    if (opened) push(to, 1); else if (mine && search && !under) push(to, 0); else if (mine) replace(to);
    if (search && has('list')) entry.form = filtered = [...body];
    if (has('memory')) shown = oneMemory(path()) ? path() : got.first ?? inColumn();
    markRow();
    recount();
    if (search && has('list') && !elsewhere && button?.id !== 'more') {
      if (scroller('list')) scroller('list').scrollTop = 0;
      if (narrow()) window.scrollTo(0, 0);
    }
    if (opened && narrow()) window.scrollTo(0, 0);
    refocus();
    // 거절의 까닭은 누른 자리에서 안 보일 수 있다
    if (got.res.status === 409 && !search) [...document.querySelectorAll('.mnote[role="alert"]')].find(seen)?.scrollIntoView({ block: 'center' });
    settled = true;
    save();
    // 거절(409)은 바뀐 것이 없다
    if (got.unlisted && latest.get('list') === got.ticket) tell(got.res.status === 409 ? 'failed' : 'unlisted');
  }

  /* ── 지금 이력의 화면 다시 받기 ── */

  // 지금 이력의 화면은 주소의 화면에 저장한 찾기(form)의 목록을 끼운 것이다
  const current = (parts, url, form) => swap(parts, null, (signal) => pageWithSearch(page(url, null, signal), form));

  // 그 답을 끼운다. settle은 초점을 옮기기 전에 자리를 놓는다
  function put(got, form, settle) {
    const has = (p) => got.parts.includes(p);
    const refocus = keepFocus(got.parts);
    place(got, path());
    if (has('list')) filtered = form;
    if (has('memory')) shown = oneMemory(path()) ? path() : got.first;
    markRow();
    if (filtered || !has('memory')) recount();
    settle?.();
    refocus();
  }

  // 새로 읽힌 찾던 화면: 나머지는 주소의 것이라 저장한 찾기만 다시 보내 목록을 바꾼다
  async function research(form) {
    const got = await swap(['list', 'notice'], null, (signal) => page('/memories', new URLSearchParams(form), signal));
    if (got) put(got, form);
  }

  // 다시 온 화면(뒤로, 앞으로, 브라우저가 그대로 꺼낸 옛 화면)은 지금 상태를 다시 받고 자리를 되돌린다
  async function revisit(was) {
    hush();
    if (!part('list') || !part('memory')) { // 그래프: 로그인과 계정만 본다
      if ((await page(path()))?.failed) tell();
      return;
    }
    settled = false;
    const url = path();
    const parts = ['nav', 'list', 'memory', 'notice'].filter(part);
    // 같은 목록으로 돌아왔으면 목록은 화면에 있다: 받기 전에 보인다
    const early = !oneMemory(url) && JSON.stringify(was.form) === JSON.stringify(filtered);
    if (early) {
      const refocus = keepFocus(parts);
      show('list');
      scrollBack(was);
      refocus();
    }
    const got = await current(parts, url, was.form);
    if (!got) return;
    // 답이 오기 전에 연 기억이 있으면 그 기억을 이 목록에 놓는다
    if (got.parts.includes('list') && openedSince(got.ticket, url)) replace(onList(url, path()));
    const back = early ? positions() : was; // 미리 보인 목록은 그사이 사람이 넘겼을 수 있다
    // 그사이 다른 기억을 열었으면 그 화면의 자리는 두고 목록의 것만 되돌린다
    put(got, was.form, () => scrollBack(got.parts.includes('memory') ? back : { ...back, y: scrollY, memory: scroller('memory')?.scrollTop }));
    settled = true;
    save();
  }

  // 겹친 뒤에 화면을 맞춘다: 도는 요청과 기다리는 찾기가 없을 때 지금 이력의 화면을 다시 받는다. 알림은 받지 않아 쓰기의
  // 것과 실패가 남고, 넘긴 자리, 열어 둔 것(거르기 창, 나머지 줄, 이력의 바뀐 곳), 고른 글(바뀐 곳·지금 글)은 그대로다
  async function mend() {
    if (!crossed || flying.size || typing || leaving) return;
    crossed = false;
    const url = path(), form = entry.form;
    const got = await current(['nav', 'list', 'memory'].filter(part), url, form);
    if (!got) return;
    const folds = () => [...document.querySelectorAll('details.filter, [data-part="memory"] details')];
    // 겹친 거르기는 기억의 주소의 ?in, ?type만 바꾼다: 같은 기억인지는 길과 split으로 본다
    const who = (memory) => { const to = new URL(memory, location.origin); return to.pathname + (to.searchParams.get('split') ?? ''); };
    const before = who(shown), here = positions(), open = folds().map((d) => d.open);
    const look = document.querySelector('input[name="look"]:checked')?.id;
    const said = saidIn(part('memory')); // 다시 받은 화면에는 쓰기의 말이 없다
    put(got, form, () => {
      const same = who(shown) === before; // 다른 기억이면 그 칸의 자리와 펼친 것, 고른 글은 처음대로다
      if (same && said && !saidIn(part('memory'))) {
        if (said.matches('.toast')) part('memory').append(said);
        else part('memory').querySelector('.sheet > .when')?.after(said);
      }
      scrollBack(same ? here : { ...here, memory: 0 });
      folds().forEach((d, i) => { if (same || d.matches('.filter')) d.open = open[i] ?? d.open; });
      const chosen = same && look && document.getElementById(look);
      if (chosen) chosen.checked = true;
    });
    settled = true;
    save();
  }

  /* ── 메뉴 서랍 ── */

  const menu = document.getElementById('menu'), work = document.querySelector('.frame > .work');
  const drawerOpen = () => !!menu?.matches(':target') && seen(menu.querySelector('.close'));

  // 서랍이 열린 동안 뒤의 화면은 누를 수도 초점이 갈 수도 없고, 여는 단추는 열렸는지 알린다. 여는 단추는 목록을 바꾸면
  // 새것이라 그때마다 다시 적는다
  function tidy() {
    const open = drawerOpen();
    if (work) work.inert = open;
    const button = document.getElementById('menu-open');
    button?.setAttribute('aria-controls', 'menu');
    button?.setAttribute('aria-expanded', String(open));
  }

  // 서랍은 :target으로 열린다. :target은 #자리로 옮겨야 바뀌므로, 이력을 늘리지 않게 바꿔 가고 주소와 state는 되돌린다
  function drawer(open, focus = true) {
    const state = history.state, y = scrollY, url = path();
    location.replace(open ? '#menu' : '#menu-open');
    history.replaceState(state, '', url);
    window.scrollTo(0, y);
    tidy(); // 초점을 주기 전에 뒤의 화면을 푼다
    if (focus) document.getElementById(open ? 'menu' : 'menu-open')?.focus({ preventScroll: true });
  }

  /* ── 듣기 ── */

  document.addEventListener('click', (e) => {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    const a = e.target.closest?.('a[href]');
    if (!a) return;
    const href = a.getAttribute('href');
    if (href === '#menu' || href === '#menu-open') {
      e.preventDefault();
      drawer(href === '#menu');
      return;
    }
    const parts = swapParts(a);
    if (!parts || a.target || a.hasAttribute('download') || a.origin !== location.origin) return;
    e.preventDefault();
    follow(a, parts);
  });

  document.addEventListener('submit', (e) => {
    const form = e.target, button = e.submitter;
    if (e.defaultPrevented) return;
    if (form.getAttribute('action') === '/logout') {
      forgotten = true;
      wipe(true);
      return;
    }
    // POST 폼만 가로챈다: GET 폼은 칸의 값이 주소가 되므로 브라우저에 맡긴다
    const method = button?.getAttribute('formmethod') ?? form.getAttribute('method');
    if (method?.toLowerCase() !== 'post' || !swapParts(form) || form.target || button?.hasAttribute('formtarget')) return;
    e.preventDefault();
    send(form, button);
  });

  document.addEventListener('input', (e) => {
    if (e.target.id !== 'q') return;
    for (const t of flying) t.typed = true; // 물은 뒤에 친 글은 그 답이 덮지 않는다
    const form = e.target.form;
    if (!form || !form.hasAttribute('data-resend') || !swapParts(form)) return;
    hush();
    typing = setTimeout(() => {
      typing = 0;
      if (form.isConnected) send(form, null, true); else mend();
    }, 250);
  });

  // graph.js보다 먼저 듣는다: 서랍을 닫은 Escape는 그래프에 가지 않는다
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape' || e.isComposing || !drawerOpen()) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    drawer(false);
  });

  addEventListener('popstate', (e) => {
    const key = e.state?.key;
    if (!key || key === entry.key) {
      if (!key && path() !== at) location.reload();
      return; // 같은 화면 안의 #자리로 옮겼다
    }
    save();
    const was = read(key) ?? { form: null, depth: 0 };
    entry = { key, form: was.form, depth: was.depth };
    at = path();
    // 옮겨 온 화면에는 서랍을 열지 않는다. WebKit은 이력을 옮겨도 :target을 그대로 둔다
    if (drawerOpen()) drawer(false, menu.contains(document.activeElement));
    revisit(was);
  });

  addEventListener('pagehide', () => {
    save();
    leaving = true;
  });
  addEventListener('pageshow', (e) => {
    if (!e.persisted) return;
    leaving = forgotten = false;
    revisit(snapshot());
  });

  // 서랍은 :target과 화면의 너비로 열리고 닫힌다: 주소의 #자리가 바뀌거나, 이력을 옮기거나, 너비가 바뀐 때다
  addEventListener('hashchange', tidy);
  addEventListener('popstate', tidy);
  addEventListener('pageshow', tidy);
  matchMedia('(max-width: 1099px)').addEventListener('change', tidy);

  /* ── 처음 ── */

  tidy();

  // graph.js도 미뤄 읽는 스크립트라 이때는 돌았다. 받지 못했으면 작은 그래프의 빈 상자를 감춘다(memory.css)
  addEventListener('DOMContentLoaded', () => {
    if (!window.orbitGraph) document.documentElement.classList.add('no-orbit');
  });

  history.scrollRestoration = 'manual';
  wipe(false);
  const was = entry.key ? read(entry.key) : null;
  if (was) entry = { key: entry.key, form: was.form, depth: was.depth };
  if (!entry.key) {
    entry.key = newKey();
    replace(location.href);
  }
  shown = inColumn();
  if (was?.form && part('list')) { // 찾던 화면이 새로 읽혔다: 저장한 찾기를 다시 보낸다
    const box = document.getElementById('q');
    if (box) box.value = new URLSearchParams(was.form).getAll('q').pop() ?? '';
    settled = false;
    document.documentElement.classList.add('restoring');
    research(was.form).finally(() => {
      document.documentElement.classList.remove('restoring');
      if (!latest.has('memory')) scrollBack(was); // 그사이 다른 기억을 열었으면 그 화면의 자리를 둔다
      settled = true;
    });
  } else if (was) {
    scrollBack(was);
  } else {
    save();
  }
})();
