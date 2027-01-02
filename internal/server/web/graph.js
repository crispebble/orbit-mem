// 기억 그래프를 캔버스에 입체로 그린다. 적용 대상마다 기울어진 점 원반이고, 가운데일수록 최근에 바뀐 기억이다. 선은 저장된
// 연결과 대체뿐이다. 이름은 올렸을 때, 고른 기억과 그 이웃, 찾은 기억에만 보인다.
//
// 지키는 것:
//   - 서버에는 window.orbitMem(app.js)의 load와 json으로만 묻는다. 로그인, 계정, 끊김은 거기서 본다.
//   - 기억의 글은 textContent와 캔버스의 fillText로만 넣는다.
//   - 사람이 읽는 글은 #words의 data-…에서만 읽는다.
//   - 색은 자료의 color와 CSS 변수(--g-…)에서 읽고, style 속성을 만들지 않는다.
//
// window.orbitGraph.around(box, id, { label, onPick, onHover })는 box에 기억 하나의 작은 그래프를 그린다. label은 그림을 읽어
// 주는 글, onPick(id)은 점을 눌렀을 때, onHover(id)는 손이 가리키는 점이 바뀌었을 때의 일이다(없으면 id는 null). { hover(id),
// end() }를 주고, 그리지 못하면 null이다. 못 그린 까닭은 알리지 않는다: 아래 목록이 같은 내용이다.
//
// 기억 화면에서는 "이어진 기억"의 [data-orbit] 칸에 스스로 그린다. app.js가 기억 칸을 바꿔 끼우면 앞의 것을 끝내고 다시 그린다.
(() => {
  'use strict';
  const TAU = Math.PI * 2, GOLD = 2.399963, DEPTH = 900;
  const SLOW = 24; // 그리기 명령이 이보다(ms) 오래 걸리는 장이 이어지면 느린 기기이고, 저절로 흔들리지 않는다
  const LATE = 34; // 장 사이가 이보다(ms) 긴 장이 이어져도 느린 기기다. 30프레임 절전(33ms)은 느림이 아니다
  const WARM = 10; // 처음과 가려졌다 돌아온 뒤의 이만큼의 장은 세지 않는다
  const IDLE = 40000; // 손대지 않고 이만큼 지나면 멈춘다
  const clamp = (v, a, b) => Math.max(a, Math.min(b, v));
  const ease = (t) => 1 - Math.pow(1 - clamp(t, 0, 1), 3);
  const rgb = (h) => [1, 3, 5].map((i) => parseInt(h.slice(i, i + 2), 16));
  const mix = (a, b, t) => a.map((v, i) => Math.round(v + (b[i] - v) * t));
  const css = (c, a) => 'rgba(' + c[0] + ',' + c[1] + ',' + c[2] + ',' + a.toFixed(3) + ')';
  const WHITE = [255, 255, 255];
  const noise = (i) => { const s = Math.sin(i * 127.1 + 311.7) * 43758.5453; return s - Math.floor(s); };

  /* ── 빛점 ── */
  const made = new Map();
  function sprite(color, kind) {
    const key = color + kind;
    if (made.has(key)) return made.get(key);
    const c = rgb(color), s = kind === 'glow' ? 128 : 64, el = document.createElement('canvas'), x = el.getContext('2d');
    el.width = el.height = s;
    const h = s / 2, f = x.createRadialGradient(h, h, 0, h, h, h);
    if (kind === 'glow') { f.addColorStop(0, css(mix(c, WHITE, .5), .8)); f.addColorStop(.08, css(mix(c, WHITE, .15), .5)); f.addColorStop(.24, css(c, .17)); f.addColorStop(.55, css(c, .045)); f.addColorStop(1, css(c, 0)); }
    else { f.addColorStop(0, css(mix(c, WHITE, .95), 1)); f.addColorStop(.34, css(mix(c, WHITE, .72), 1)); f.addColorStop(.7, css(mix(c, WHITE, .12), 1)); f.addColorStop(.88, css(c, 1)); f.addColorStop(1, css(c, 0)); }
    x.fillStyle = f; x.fillRect(0, 0, s, s);
    made.set(key, el);
    return el;
  }

  /* ── 그림 ── */
  // engine은 canvas에 scene({ nodes, links, groups })을 그린다. o.local은 기억 하나의 작은 그림이다. 2d를 못 쓰면 null.
  function engine(canvas, scene, o) {
    const g = canvas.getContext('2d');
    if (!g) return null;
    const still = matchMedia('(prefers-reduced-motion: reduce)').matches;
    let slow = false; // 그리기가 느린 기기: 움직임 줄이기처럼 손댈 때만 그린다
    const calm = () => still || slow;
    const styles = getComputedStyle(canvas), font = getComputedStyle(document.body).fontFamily;
    const look = (name) => styles.getPropertyValue('--g-' + name).trim();
    const tag = look('tag'), tagLine = look('tag-line'), tagText = look('tag-text'), tagStrong = look('tag-strong'), tagInk = look('tag-ink');
    const orbit = rgb(look('orbit')), orbitFar = rgb(look('orbit-far')), pulse = look('pulse'), spark = look('spark');

    /* ── 자료와 자리 ── */
    const groups = scene.groups.map((x) => Object.assign({}, x, { c: rgb(x.color) }));
    const gby = new Map(groups.map((x) => [x.key, x]));
    const nodes = scene.nodes.map((n, i) => Object.assign({ i, lit: 0, sx: 0, sy: 0, k: 1, deg: 0 }, n, { g: gby.get(n.group) }));
    const by = new Map(nodes.map((n) => [n.id, n]));
    const near = new Map(nodes.map((n) => [n.id, new Set()]));
    const edges = scene.links.filter((l) => by.has(l.a) && by.has(l.b)).map((l) => { near.get(l.a).add(l.b); near.get(l.b).add(l.a); return { a: by.get(l.a), b: by.get(l.b), old: l.old, c: mix(by.get(l.a).g.c, by.get(l.b).g.c, .5) }; });
    for (const n of nodes) { n.deg = near.get(n.id).size; n.r = n.size || 1.9 + Math.sqrt(n.deg) * 1.15 + (n.pinned ? .8 : 0); }
    const order = nodes.slice().sort((a, b) => a.born - b.born); order.forEach((n, i) => { n.turn = i; });
    let extent = [1, 1], shape = 0;

    function place() {
      if (o.local) {
        if (shape) return; shape = 1;
        const far = nodes.some((n) => n.ring === 2), R = far ? 176 : 108;
        for (const x of groups) Object.assign(x, { x: 0, y: 0, z: 0, R, a: .98, b: -.1, spin: 0 });
        for (const n of nodes) { n.rad = n.ring === 2 ? 176 : n.ring ? 104 : 0; n.a0 = n.deg0 * Math.PI / 180; n.w = 0; }
        extent = [R * 2, R * 1.24];
        return;
      }
      // 카드가 열려도 점은 제자리에 있다: 배치는 카드가 없을 때의 빈 자리로 정한다.
      const room = o.pad(false);
      const aspect = clamp((W - room.l - room.r) / Math.max(1, H - room.t - room.b), .45, 2.2), sx = Math.sqrt(aspect), sy = 1 / sx;
      // 배치가 달라질 만큼 모양이 바뀐 때만 새로 놓는다. 경계 언저리에서 폭이 조금 바뀌는 것은 그대로 둔다
      if (shape && Math.abs(aspect * 6 - shape) < .75) return; shape = Math.round(aspect * 6);
      const count = new Map(); for (const n of nodes) count.set(n.group, (count.get(n.group) || 0) + 1);
      for (const x of groups) { x.n = count.get(x.key) || 0; x.R = 8.6 * Math.sqrt(x.n) + 10; }
      // 여러 배치를 만들어 보고 이 화면을 가장 크게 채우는 것을 고른다. 같은 자료와 같은 모양이면 늘 같은 배치다.
      let best = null;
      for (let seed = 0; seed < 36; seed++) {
        const put = [];
        groups.forEach((x, gi) => {
          const from = (x.parent && put.find((p) => p.key === x.parent)) || { x: 0, y: 0 };
          for (let i = 0; i < 6000; i++) {
            const rr = i * 1.3, t = i * .33 * (seed % 2 ? 1 : -1) + gi * 2.1 + seed * .61, X = from.x + rr * Math.cos(t) * sx, Y = from.y + rr * Math.sin(t) * sy;
            if (put.every((p) => Math.hypot(X - p.x, (Y - p.y) * 1.12) > (x.R + p.R) * (p.key === x.parent ? .9 : .98) + 7)) { put.push({ key: x.key, x: X, y: Y, R: x.R }); return; }
          }
          put.push({ key: x.key, x: from.x, y: from.y, R: x.R }); // 빈 곳을 못 찾아도 그 자리에는 둔다
        });
        const box = [Math.min(...put.map((p) => p.x - p.R)), Math.max(...put.map((p) => p.x + p.R)), Math.min(...put.map((p) => p.y - p.R * .9)), Math.max(...put.map((p) => p.y + p.R * .9))];
        const fill = Math.min((W - room.l - room.r) / (box[1] - box[0]), (H - room.t - room.b) / (box[3] - box[2]));
        if (!best || fill > best.fill) best = { fill, put, box };
      }
      const { put, box } = best, mx = (box[0] + box[1]) / 2, my = (box[2] + box[3]) / 2;
      const at = new Map(put.map((p) => [p.key, p]));
      groups.forEach((x, gi) => { const p = at.get(x.key); x.x = p.x - mx; x.y = p.y - my; x.z = (noise(gi + 3) - .5) * 190; x.a = (gi % 2 ? -1 : 1) * (.42 + noise(gi) * .46); x.b = (noise(gi + 9) - .5) * 1.1; x.spin = (gi % 2 ? 1 : -1) * .018; });
      extent = [box[1] - box[0], box[3] - box[2]];
      const mine = new Map(groups.map((x) => [x.key, []]));
      for (const n of nodes) mine.get(n.group).push(n);
      for (const list of mine.values()) list.sort((a, b) => b.at - a.at).forEach((n, i) => { n.rad = 8.6 * Math.sqrt(i + .35); n.a0 = i * GOLD; n.w = (noise(n.i) - .5) * 14; n.rank = i; });
    }

    /* ── 보는 자리 ── */
    let W = 0, H = 0, D = 1, pad = { l: 0, r: 0, t: 0, b: 0 }, base = 1;
    const cam = { x: 0, y: 0, z: 0, zoom: 1, cx: 0, cy: 0, yaw: 0, pitch: 0 }, goal = { x: 0, y: 0, z: 0, zoom: 1, yaw: 0, pitch: 0 };
    let sel = null, follow = false, hover = null, focus = null, peek = null, match = null, cut = 1, time = still ? 9 : 0, dead = false, raf = 0, last = 0, chained = false, touched = performance.now(), mouse = null, took = 0;
    function size() {
      const w = canvas.clientWidth, h = canvas.clientHeight; if (!w || !h) return false;
      pad = o.pad(!!sel);
      const d = Math.min(2, window.devicePixelRatio || 1), was = shape;
      if (w !== W || h !== H || d !== D) { W = w; H = h; D = d; canvas.width = W * D; canvas.height = H * D; }
      place();
      base = Math.max(.01, Math.min((W - pad.l - pad.r) / extent[0], (H - pad.t - pad.b) / extent[1]) * (o.local ? .98 : .97));
      // 배치가 바뀌면 보던 곳이 옮겨 간다: 고른 기억은 다시 따라가고, 고른 적용 대상은 다시 겨눈다. 배치가 그대로면 사람이
      // 끌거나 키워 둔 자리를 둔다
      if (was && shape !== was) {
        if (sel) follow = true; else if (focus) toZone(); else goal.x = goal.y = goal.z = 0;
      }
      return true;
    }
    // toZone은 고른 묶음(focus)이 빈 자리에 차게 겨눈다.
    function toZone() {
      const gs = groups.filter((x) => focus.has(x.key) && x.n); if (!gs.length) return;
      const a = Math.min(...gs.map((x) => x.x - x.R)), b = Math.max(...gs.map((x) => x.x + x.R)), c = Math.min(...gs.map((x) => x.y - x.R)), d = Math.max(...gs.map((x) => x.y + x.R));
      follow = false; goal.x = (a + b) / 2; goal.y = (c + d) / 2; goal.z = 0; goal.zoom = clamp(Math.min(extent[0] / (b - a), extent[1] / (d - c)) * .78, 1, 4);
    }
    const spot = (n) => {
      const x = n.g, q = ease((time - (o.local ? n.ring * .12 : .1 + (n.rank || 0) * Math.min(.006, 3 / nodes.length))) / 1.2), r = n.rad * q;
      const a = n.a0 + (o.local ? (calm() ? 0 : Math.sin(time * .22) * .12) : x.spin * time) - (1 - q) * 2.4, c = r * Math.cos(a), s = r * Math.sin(a);
      const ca = Math.cos(x.a), sa = Math.sin(x.a), cb = Math.cos(x.b), sb = Math.sin(x.b);
      n.q = q;
      n.x = x.x + c * cb + s * sa * sb + n.w * sb * ca; n.y = x.y + s * ca - n.w * sa; n.z = x.z - c * sb + s * sa * cb + n.w * cb * ca;
    };
    function project(x, y, z) {
      x -= cam.x; y -= cam.y; z -= cam.z;
      const cy = Math.cos(cam.yaw), sy = Math.sin(cam.yaw), cp = Math.cos(cam.pitch), sp = Math.sin(cam.pitch);
      const x1 = x * cy - z * sy, z1 = x * sy + z * cy, y1 = y * cp - z1 * sp, z2 = y * sp + z1 * cp, k = base * cam.zoom * DEPTH / Math.max(120, DEPTH + z2);
      return [cam.cx + x1 * k, cam.cy + y1 * k, k, z2];
    }
    // 고름·올림·찾기·묶음에 따라 얼마나 밝은가
    function level(n) {
      if (n.turn / nodes.length > cut) return 0;
      const at = sel || hover;
      if (at) { if (n.id === at) return 1.7; if (near.get(at).has(n.id)) return 1.4; if (o.local) return .9; if (match) return match.has(n.id) ? 1 : .1; return sel ? .14 : .42; }
      if (match) return match.has(n.id) ? 1.5 : .09;
      if (peek) return peek.has(n.group) ? 1.3 : .16;
      if (focus) return focus.has(n.group) ? 1.15 : .1;
      return 1;
    }

    /* ── 그리기 ── */
    const pulses = [];
    function ring(x, R, c, light, phase, quiet) {
      const ca = Math.cos(x.a), sa = Math.sin(x.a), cb = Math.cos(x.b), sb = Math.sin(x.b), N = 96;
      const at = (a) => { const u = R * Math.cos(a), v = R * Math.sin(a); return project(x.x + u * cb + v * sa * sb, x.y + v * ca, x.z - u * sb + v * sa * cb); };
      const path = new Path2D(); for (let i = 0; i <= N; i++) { const p = at(i / N * TAU); if (i) path.lineTo(p[0], p[1]); else path.moveTo(p[0], p[1]); } path.closePath();
      g.strokeStyle = css(c, light * .2); g.lineWidth = 1; g.stroke(path);
      if (quiet || !g.createConicGradient) return;
      const o0 = project(x.x, x.y, x.z), head = at(phase), f = g.createConicGradient(Math.atan2(head[1] - o0[1], head[0] - o0[0]), o0[0], o0[1]);
      const stops = [[.4, 0], [.21, .11], [.09, .32], [.025, .62], [0, .95]];
      f.addColorStop(0, css(c, 0)); f.addColorStop(.58, css(c, 0));
      for (const [d, v] of stops) f.addColorStop(1 - d, css(mix(c, WHITE, v * .7), v * light));
      g.strokeStyle = f; g.lineWidth = o.local ? 7 : 4; g.globalAlpha = .16; g.stroke(path); g.globalAlpha = 1; g.lineWidth = o.local ? 1.45 : 1.3; g.stroke(path);
      dot('glow', spark, head[0], head[1], o.local ? 10 : 8, light); g.globalAlpha = 1;
    }
    const bend = (e) => { const a = e.a, b = e.b, d = Math.hypot(a.x - b.x, a.y - b.y, a.z - b.z), lift = o.local ? .1 : .2; return project((a.x + b.x) / 2, (a.y + b.y) / 2 - d * lift, (a.z + b.z) / 2 - d * lift); };
    const along = (a, m, b, t) => { const s = 1 - t; return [s * s * a[0] + 2 * s * t * m[0] + t * t * b[0], s * s * a[1] + 2 * s * t * m[1] + t * t * b[1]]; };
    const dot = (kind, color, x, y, r, a) => { if (a <= .004) return; g.globalAlpha = Math.min(1, a); g.drawImage(sprite(color, kind), x - r, y - r, r * 2, r * 2); };

    function label(text, x, y, strong, taken, mode, r) {
      g.font = (strong ? '600 13px ' : '500 12px ') + font;
      const most = o.local ? (W < 520 ? 10 : 22) : 26, letters = Array.from(text), t = letters.length > most ? letters.slice(0, most).join('').trimEnd() + '…' : text, w = g.measureText(t).width + 14, h = strong ? 24 : 21;
      // 제자리, 반대쪽, 한 줄 위아래 차례로 빈 곳을 찾고, 없으면 숨는다. 고른 것과 가리킨 것은 늘 보인다.
      const right = x + r + 9, left = x - r - 9 - w, mid = y - h / 2, up = y - r - h - 9, down = y + r + 9, c = x - w / 2, row = h + 3;
      const tries = mode === 'up' ? [[c, up], [c, up - row], [c, down], [right, mid], [left, mid], [c, up - 2 * row]]
        : mode === 'down' ? [[c, down], [c, down + row], [c, up], [right, mid], [left, mid], [c, down + 2 * row]]
        : (mode === 'left' ? [left, right] : [right, left]).map((q) => [q, mid]).concat([[right, mid + row], [right, mid - row], [left, mid + row], [left, mid - row], [c, down + 2], [c, up - 2]]);
      const fits = ([q, v]) => q >= pad.l + 6 && q + w <= W - pad.r - 6 && v >= pad.t + 2 && v + h <= H - pad.b - 2;
      const free = ([q, v]) => !taken.some((z) => q < z[0] + z[2] + 3 && q + w + 3 > z[0] && v < z[1] + z[3] + 2 && v + h + 2 > z[1]);
      let found = tries.find((p) => fits(p) && free(p));
      if (!found && strong) found = [clamp(tries[0][0], pad.l + 6, W - pad.r - w - 6), clamp(tries[0][1], pad.t + 2, H - pad.b - h - 2)];
      if (!found) return;
      const [bx, top] = found;
      taken.push([bx, top, w, h]);
      g.globalAlpha = 1; g.fillStyle = strong ? tagStrong : tag; g.beginPath();
      if (g.roundRect) g.roundRect(bx, top, w, h, 7); else g.rect(bx, top, w, h);
      g.fill();
      if (!strong) { g.strokeStyle = tagLine; g.lineWidth = 1; g.stroke(); }
      g.fillStyle = strong ? tagInk : tagText; g.textBaseline = 'middle'; g.fillText(t, bx + 7, top + h / 2 + .5);
    }

    function draw(dt) {
      const quiet = calm(), k1 = quiet ? 1 : 1 - Math.exp(-dt * 5.2), k2 = quiet ? 1 : 1 - Math.exp(-dt * 8);
      for (const n of nodes) { spot(n); n.lit += (level(n) - n.lit) * k2; }
      if (sel && follow) { const n = by.get(sel); goal.x = n.x; goal.y = n.y; goal.z = n.z; }
      const sway = quiet ? 0 : 1, mx = mouse && !quiet ? (mouse[0] / W - .5) : 0, my = mouse && !quiet ? (mouse[1] / H - .5) : 0;
      goal.yaw = sway * Math.sin(time * .16) * (o.local ? .16 : .2) + mx * .34; goal.pitch = sway * Math.sin(time * .11) * .07 - my * .2;
      const at = [pad.l + (W - pad.l - pad.r) / 2, pad.t + (H - pad.t - pad.b) / 2];
      if (!cam.cx) { cam.cx = at[0]; cam.cy = at[1]; }
      cam.cx += (at[0] - cam.cx) * k1; cam.cy += (at[1] - cam.cy) * k1;
      for (const f of ['x', 'y', 'z', 'zoom', 'yaw', 'pitch']) cam[f] += (goal[f] - cam[f]) * k1;
      g.setTransform(D, 0, 0, D, 0, 0); g.clearRect(0, 0, W, H); g.lineCap = 'round';

      // 묶음의 옅은 빛과 테두리 궤도. 작은 그림의 묶음은 모두 가운데에 겹쳐 있어 하나만 그린다.
      g.globalCompositeOperation = 'lighter';
      for (const x of o.local ? groups.slice(0, 1) : groups) {
        const lit = o.local ? 1 : peek ? (peek.has(x.key) ? 1.5 : .2) : focus && !focus.has(x.key) ? .15 : sel || match ? .35 : 1, p = project(x.x, x.y, x.z), q = ease(time / 1.6);
        dot('glow', x.color, p[0], p[1], x.R * p[2] * (o.local ? 1.5 : 2.5), (o.local ? .5 : .17) * lit * q * Math.min(1, cut * 1.5));
        g.globalAlpha = 1;
        if (o.local) { ring(x, 104, orbit, q, time * .5); if (nodes.some((n) => n.ring === 2)) ring(x, 176, orbitFar, .6 * q, time * .26 + 2); ring(x, 52, orbitFar, .8 * q, 0, true); }
        else if (x.n) { ring(x, x.R + 5, x.c, .62 * lit * q, time * .24 + x.n); ring(x, x.R * .62, x.c, .26 * lit * q, 0, true); ring(x, x.R * .3, x.c, .2 * lit * q, 0, true); }
      }
      for (const n of nodes) { const p = project(n.x, n.y, n.z); n.sx = p[0]; n.sy = p[1]; n.k = p[2]; n.d = clamp(1.05 - p[3] / 900, .5, 1.25); }

      // 선
      const at2 = sel || hover;
      for (const e of edges) {
        e.p = null;
        const on = Math.min(e.a.lit, e.b.lit) * Math.min(e.a.q, e.b.q); if (on < .02) continue;
        const ax = e.a.sx, ay = e.a.sy, bx = e.b.sx, by2 = e.b.sy;
        if (Math.max(ax, bx) < -40 || Math.min(ax, bx) > W + 40 || Math.max(ay, by2) < -40 || Math.min(ay, by2) > H + 40) continue;
        const hot = at2 && (e.a.id === at2 || e.b.id === at2), m = bend(e), a = [ax, ay], b = [bx, by2];
        if (hot || o.local) { const f = g.createLinearGradient(ax, ay, bx, by2), s = hot ? .95 : .4; f.addColorStop(0, css(mix(e.a.g.c, WHITE, .2), s)); f.addColorStop(1, css(mix(e.b.g.c, WHITE, .2), s)); g.strokeStyle = f; g.lineWidth = hot ? 1.5 : 1; }
        else { g.strokeStyle = css(e.c, clamp(.3 * on, 0, .5)); g.lineWidth = .8; }
        g.setLineDash(e.old ? [2, 5] : []);
        g.beginPath(); g.moveTo(ax, ay); g.quadraticCurveTo(m[0], m[1], bx, by2); g.stroke();
        e.p = [a, m, b];
      }
      g.setLineDash([]);

      // 선을 따라 흐르는 빛
      if (!quiet) {
        const pool = at2 ? edges.filter((e) => e.p && (e.a.id === at2 || e.b.id === at2)) : match || focus ? [] : edges;
        const want = at2 ? Math.min(8, pool.length * 2) : o.local ? Math.min(3, pool.length) : 9;
        if (pulses.length < want && pool.length && Math.random() < dt * 5) { const e = pool[Math.random() * pool.length | 0]; pulses.push({ e, t: 0, v: .55 + Math.random() * .4, back: at2 ? e.b.id === at2 : Math.random() < .5 }); }
        for (let i = pulses.length - 1; i >= 0; i--) {
          const u = pulses[i]; u.t += dt * u.v; if (u.t > 1.15 || !u.e.p) { pulses.splice(i, 1); continue; }
          const near2 = Math.min(1, Math.min(u.e.a.lit, u.e.b.lit));
          for (let j = 0; j < 7; j++) { const t = u.t - j * .022; if (t < 0 || t > 1) continue; const p = along(u.e.p[0], u.e.p[1], u.e.p[2], u.back ? 1 - t : t); dot('glow', pulse, p[0], p[1], (j ? 4.6 - j * .45 : 8), (j ? .55 - j * .07 : .95) * near2); }
        }
      }

      // 점
      const list = nodes.filter((n) => n.lit > .01 && n.sx > -60 && n.sx < W + 60 && n.sy > -60 && n.sy < H + 60).sort((a, b) => a.k - b.k);
      const grow = o.local ? 1 : Math.pow(cam.zoom, -.5) * clamp(Math.pow(base, -.35), .8, 1.25);
      for (const n of list) { n.R = Math.max(1.1, n.r * n.k * grow * (n.lit > 1.3 ? 1.25 : 1)); dot('glow', n.g.color, n.sx, n.sy, n.R * (n.lit > 1.3 ? 6.4 : 4.3), .62 * n.lit * n.d * n.q); }
      g.globalCompositeOperation = 'source-over';
      for (const n of list) {
        if (n.old) { g.globalAlpha = Math.min(1, n.lit * n.q); g.strokeStyle = css(n.g.c, .9); g.lineWidth = 1.1; g.setLineDash([2, 2.5]); g.beginPath(); g.arc(n.sx, n.sy, Math.max(3, n.R), 0, TAU); g.stroke(); g.setLineDash([]); }
        else {
          const a = (.34 + .66 * Math.min(1, n.lit)) * clamp(n.d, .62, 1) * n.q * clamp(n.lit * 3, 0, 1);
          dot('core', n.g.color, n.sx, n.sy, n.R, a);
          if (o.local ? n.ring < 2 : n.deg > 4 || n.lit > 1.3) { g.globalAlpha = a * (o.local ? .8 : .55); g.strokeStyle = css(mix(n.g.c, WHITE, .3), 1); g.lineWidth = 1; g.beginPath(); g.arc(n.sx, n.sy, n.R + (o.local ? (n.ring ? 5 : 8) : Math.max(2.4, n.R * .55)), 0, TAU); g.stroke(); }
        }
      }
      // 가운데(고른) 기억의 퍼지는 고리
      const me = by.get(sel || (o.local ? o.center : ''));
      if (me && me.lit > .01) for (const s of quiet ? [.35] : [0, .5]) { const f = quiet ? s : (time * .34 + s) % 1; g.globalAlpha = (1 - f) * .75; g.strokeStyle = css(mix(me.g.c, WHITE, .45), 1); g.lineWidth = 1.4; g.beginPath(); g.arc(me.sx, me.sy, me.R + 8 + f * (o.local ? 34 : 26), 0, TAU); g.stroke(); }

      // 이름
      const taken = [], say = (n, strong, mode) => { if (n && n.lit > .2 && n.q > .6) label(n.title, n.sx, n.sy, strong, taken, mode || 'side', n.R); };
      if (o.local) {
        for (const n of nodes) if (n.ring === 1 || n.ring === 0) taken.push([n.sx - n.R - 2, n.sy - n.R - 2, n.R * 2 + 4, n.R * 2 + 4]);
        if (hover) say(by.get(hover), true, by.get(hover).sy < cam.cy ? 'up' : 'down');
        for (const n of nodes) if (n.ring === 1 && n.id !== hover) say(n, false, n.sy < cam.cy - 4 ? 'up' : 'down');
      } else {
        const ties = at2 ? [...near.get(at2)].map((i) => by.get(i)) : [], me2 = at2 && by.get(at2), lean = ties.reduce((v, n) => v + n.sx - me2.sx, 0);
        for (const n of ties) taken.push([n.sx - n.R - 3, n.sy - n.R - 3, n.R * 2 + 6, n.R * 2 + 6]);
        if (sel) say(by.get(sel), true, lean > 0 ? 'left' : 'side'); if (hover && hover !== sel) say(by.get(hover), true);
        if (at2) ties.sort((a, b) => b.deg - a.deg).slice(0, 12).forEach((n) => { if (n.id !== hover) say(n, false, n.sx < me2.sx ? 'left' : 'side'); });
        else if (match) { const got = nodes.filter((n) => match.has(n.id)); if (got.length < 80) { for (const n of got) taken.push([n.sx - n.R - 4, n.sy - n.R - 4, n.R * 2 + 8, n.R * 2 + 8]); got.sort((a, b) => b.at - a.at).slice(0, W < 520 ? 8 : 14).forEach((n) => say(n)); } }
      }
      g.globalAlpha = 1;
    }

    /* ── 도는 때 ── */
    // 두 가지를 본다. 그리기 명령에 걸린 시간과, 이어서 그린 장 사이의 시간이다. 캔버스는 명령 뒤에 더 칠해서, 명령이
    // 짧아도 장 사이가 긴 기기가 있다. 열두 장 가운데 여덟 장이 넘으면 느린 기기다.
    const costs = [], gaps = [];
    let skip = WARM;
    const often = (list, over) => { list.push(over ? 1 : 0); if (list.length > 12) list.shift(); return list.reduce((a, b) => a + b, 0) >= 8; };
    function weigh(cost, gap) {
      if (skip > 0) { skip--; return; }
      const heavy = often(costs, cost > SLOW), late = gap !== null && often(gaps, gap > LATE);
      if (heavy || late) { slow = true; time = 9; pulses.length = 0; canvas.dataset.calm = 'slow'; }
    }
    function frame(now) {
      raf = 0; if (dead) return; if (!canvas.isConnected) { end(); return; }
      const gap = now - last, dt = Math.min(.05, gap / 1000 || .016); last = now;
      if (!calm()) time += dt;
      const from = performance.now(), shaped = shape, moving = !calm();
      if (size()) { draw(dt); took = performance.now() - from; if (moving && shape === shaped) weigh(took, chained ? gap : null); }
      chained = !calm() && !document.hidden && now - touched < IDLE;
      // 느린 기기로 바뀐 장은 밝기와 자리가 가던 중이다: 멈춘 모양으로 한 장 더 그린다
      if (chained || (moving && slow)) raf = requestAnimationFrame(frame);
    }
    const wake = () => { if (dead) return; touched = performance.now(); if (!raf) { chained = false; last = performance.now(); raf = requestAnimationFrame(frame); } };
    const seen = () => { if (!document.hidden) { skip = WARM; costs.length = gaps.length = 0; chained = false; wake(); } };
    document.addEventListener('visibilitychange', seen);
    const ro = new ResizeObserver(wake); ro.observe(canvas);
    function end() { dead = true; cancelAnimationFrame(raf); ro.disconnect(); document.removeEventListener('visibilitychange', seen); }

    /* ── 손 ── */
    const hitAt = (x, y, slack) => { let best = null, far = slack; for (const n of nodes) { if (n.lit < .05 || (o.local && n.ring === 0)) continue; const d = Math.hypot(n.sx - x, n.sy - y) - (n.R || 0); if (d < far) { far = d; best = n.id; } } return best; };
    const local = (e) => { const b = canvas.getBoundingClientRect(); return [e.clientX - b.left, e.clientY - b.top]; };
    const cursor = (on, drag) => { canvas.classList.toggle('point', on); canvas.classList.toggle('drag', drag); };
    const point = (id) => { if (id === hover) return; hover = id; o.onHover?.(id); }; // 손이 가리키는 점
    const hands = new Map(); let moved = 0, pinch = 0, finger = false;
    function zoomAt(f, x, y) { const z = clamp(goal.zoom * f, .7, 9), r = z / goal.zoom; if (x !== undefined) { const k = base * goal.zoom; goal.x += (x - cam.cx) / k * (1 - 1 / r); goal.y += (y - cam.cy) / k * (1 - 1 / r); follow = false; } goal.zoom = z; wake(); }
    canvas.addEventListener('pointerdown', (e) => { const p = local(e); finger = e.pointerType !== 'mouse'; if (!hands.size) moved = 0; hands.set(e.pointerId, p); pinch = 0; if (!o.local) canvas.setPointerCapture(e.pointerId); wake(); });
    canvas.addEventListener('pointermove', (e) => {
      const p = local(e), was = hands.get(e.pointerId);
      if (e.pointerType === 'mouse') mouse = p;
      if (was && !o.local) {
        if (hands.size === 2) { const other = [...hands.entries()].find(([i]) => i !== e.pointerId)[1], d = Math.hypot(p[0] - other[0], p[1] - other[1]); if (pinch) zoomAt(d / pinch, (p[0] + other[0]) / 2, (p[1] + other[1]) / 2); pinch = d; moved = 99; }
        else if (hands.size === 1) { const dx = p[0] - was[0], dy = p[1] - was[1]; moved += Math.abs(dx) + Math.abs(dy); if (moved > 5) { const k = base * cam.zoom; follow = false; goal.x -= dx / k; goal.y -= dy / k; cam.x -= dx / k; cam.y -= dy / k; cursor(false, true); } }
        hands.set(e.pointerId, p);
      } else if (e.pointerType === 'mouse') { point(hitAt(p[0], p[1], 9)); cursor(!!hover, false); }
      wake();
    });
    const up = (e) => { hands.delete(e.pointerId); pinch = 0; cursor(false, false); wake(); };
    canvas.addEventListener('pointerup', up); canvas.addEventListener('pointercancel', up);
    // 고르기는 click에서 한다. 손을 뗄 때 하면 바뀐 화면의 다른 것이 이어서 눌린다.
    canvas.addEventListener('click', (e) => { if (moved > 5) return; const p = local(e), id = hitAt(p[0], p[1], finger ? 22 : 9); if (id || !o.local) o.onPick(id); wake(); });
    canvas.addEventListener('pointerleave', () => { mouse = null; point(null); wake(); });
    if (!o.local) canvas.addEventListener('wheel', (e) => { e.preventDefault(); const p = local(e); zoomAt(Math.exp(-e.deltaY * (e.ctrlKey ? .01 : .0016)), p[0], p[1]); }, { passive: false });

    const api = {
      select(id) { sel = by.has(id) ? id : null; follow = !!sel; if (sel) goal.zoom = Math.max(goal.zoom, 2.7); else if (!focus) api.fit(); wake(); },
      focus(keys) {
        focus = keys ? new Set(keys) : null; if (!focus) { api.fit(); return; }
        toZone(); wake();
      },
      peek(keys) { const s = keys ? new Set(keys) : null; if (s || peek) { peek = s; wake(); } },
      match(set) { match = set; wake(); },
      cut(v) { cut = v; wake(); return order[clamp(Math.ceil(v * nodes.length) - 1, 0, nodes.length - 1)]; },
      zoom(f) { zoomAt(f); }, fit() { follow = false; goal.x = goal.y = goal.z = 0; goal.zoom = 1; wake(); },
      hover(id) { const next = by.has(id) ? id : null; if (next !== hover) { hover = next; wake(); } },
      // 화면 확인 도구가 점의 자리, 그린 점과 선, 한 장에 걸린 시간을 읽는다
      parts: () => ({ nodes: nodes.map((n) => n.id), links: edges.map((e) => [e.a.id, e.b.id].sort().join(' ')) }),
      at(id) { const n = by.get(id); return n && { x: n.sx, y: n.sy, lit: n.lit }; },
      cost: () => took,
      end,
    };
    if (still) canvas.dataset.calm = 'still';
    size(); // 자리를 먼저 정해야 만들자마자 묶음이나 기억으로 갈 수 있다.
    wake();
    return api;
  }

  // sceneOf는 /graph.json의 답을 그림의 자료로 바꾼다.
  function sceneOf(data) {
    const key = (n) => data.places[n].id;
    const nodes = data.memories.map((m) => ({ id: m.id, title: m.title, group: key(m.in), at: m.at, born: m.made, pinned: !!m.core, old: !!m.old }));
    const links = [];
    for (const kind of data.lines) for (const [a, b] of kind.of) links.push({ a: nodes[a].id, b: nodes[b].id, old: kind.kind === 'replaced' });
    return { nodes, links, groups: data.places.map((p) => ({ key: p.id, color: p.color, parent: p.under })) };
  }

  /* ── 기억 하나의 작은 그림 ── */
  // 바로 이어진 것이 안쪽 궤도, 한 번 더 건너간 것이 바깥 궤도다.
  function ringsOf(scene, center) {
    const by = new Map(scene.nodes.map((n) => [n.id, n]));
    // 두 기억 사이에 연결과 대체가 함께 있어도 상대는 한 번, 선은 한 줄이다(대체면 점선)
    const ties = (id) => {
      const out = new Map();
      for (const l of scene.links) {
        const other = l.a === id ? l.b : l.b === id ? l.a : null;
        if (other !== null && other !== id) out.set(other, { id: other, old: l.old || !!(out.get(other) || {}).old });
      }
      return [...out.values()];
    };
    const lines = new Map(), line = (a, b, old) => { const key = a < b ? a + ' ' + b : b + ' ' + a; if (!lines.has(key)) lines.set(key, { a, b, old }); };
    // 안쪽 궤도는 아홉까지다: 승인된 시안의 수이고, 더 많으면 점이 겹친다. 모든 이어진 기억은 아래 목록에 있다
    const inner = ties(center).slice(0, 9), taken = new Set([center].concat(inner.map((t) => t.id)));
    const start = inner.length === 1 ? -32 : inner.length === 2 ? -152 : inner.length === 3 ? -148 : -90;
    const nodes = [Object.assign(by.get(center), { ring: 0, deg0: 0, size: 7, old: false })];
    inner.forEach((t, i) => { t.deg = start + 360 / inner.length * i; nodes.push(Object.assign(by.get(t.id), { ring: 1, deg0: t.deg, size: 4.6 })); line(center, t.id, t.old); });
    for (const t of inner) {
      const next = ties(t.id).filter((x) => x.id !== center);
      next.filter((x) => !taken.has(x.id)).slice(0, 5).forEach((x, k) => {
        taken.add(x.id);
        nodes.push(Object.assign(by.get(x.id), { ring: 2, deg0: t.deg + (k % 2 ? 1 : -1) * Math.min(38 + (k >> 1) * 20, (150 + (k >> 1) * 40) / inner.length), size: 2.8 }));
      });
      for (const x of next) if (taken.has(x.id)) line(t.id, x.id, x.old);
    }
    const mine = by.get(center).group;
    return { nodes, links: [...lines.values()], groups: scene.groups.slice().sort((a, b) => (b.key === mine) - (a.key === mine)) };
  }

  const pageOf = (id) => '/memories/' + encodeURIComponent(id);

  async function around(box, id, o = {}) {
    const server = window.orbitMem, canvas = document.createElement('canvas');
    if (!server || !canvas.getContext('2d')) return null;
    const data = await server.json('/graph.json?around=' + encodeURIComponent(id), undefined, true);
    if (!data || !box.isConnected || !data.memories.some((m) => m.id === id)) return null;
    canvas.setAttribute('role', 'img');
    canvas.setAttribute('aria-label', o.label || '');
    box.classList.add('gorbit');
    box.hidden = false;
    box.prepend(canvas);
    return engine(canvas, ringsOf(sceneOf(data), id), { local: true, center: id, pad: () => ({ l: 20, r: 20, t: 44, b: 28 }), onPick: o.onPick || ((v) => location.assign(pageOf(v))), onHover: o.onHover });
  }
  window.orbitGraph = { around };

  /* ── 기억 화면 ── */
  const column = document.querySelector('[data-part="memory"]');
  if (column) orbits(column);

  // 기억 칸(column)의 작은 그래프를 칸의 내용과 함께 새로 그린다. 그래프는 화면에 보일 때 그린다: 좁은 화면의 목록만 보는
  // 사람은 받지 않는다. 점과 목록의 줄은 서로를 밝히고, 점을 누르면 줄을 누른 것과 같다(app.js가 부분만 바꾼다).
  function orbits(column) {
    // 상자의 자리는 처음부터 있다(memory.css). 그리지 못하는 화면에서는 감춘다
    const able = window.orbitMem && document.createElement('canvas').getContext('2d');
    let graph = null, seen = null, turn = 0;
    function draw() {
      const mine = ++turn;
      seen?.disconnect();
      graph?.end();
      graph = null;
      const box = column.querySelector('[data-orbit]');
      if (!box) return;
      if (!able) { box.hidden = true; return; }
      const rows = new Map([...column.querySelectorAll('.ties a')].map((a) => [a.id.slice('tie-'.length), a]));
      for (const [id, a] of rows) {
        const on = () => graph?.hover(id), off = () => graph?.hover(null);
        a.addEventListener('pointerenter', on);
        a.addEventListener('focus', on);
        a.addEventListener('pointerleave', off);
        a.addEventListener('blur', off);
      }
      function pick(id) {
        let a = id && rows.get(id);
        if (a) { a.click(); return; }
        if (!id) return;
        // 두 걸음 건너의 기억은 줄이 없다: 같은 꼴의 링크를 만들어 누른다. 거르기(주소의 뒷부분)는 다른 줄의 것이다
        a = document.createElement('a');
        a.href = pageOf(id) + (rows.values().next().value?.search ?? '');
        a.dataset.swap = 'memory notice';
        box.append(a);
        a.click();
        a.remove();
      }
      seen = new IntersectionObserver(async (entries) => {
        if (!entries.some((e) => e.isIntersecting)) return;
        seen.disconnect();
        const made = await around(box, box.dataset.orbit, { label: box.dataset.label, onPick: pick,
          onHover: (id) => { for (const [k, a] of rows) a.classList.toggle('lit', k === id); } });
        if (mine !== turn) made?.end(); // 그사이 다른 기억을 끼웠다
        else if (made) graph = window.orbitGraph.memory = made; // 화면 확인 도구가 점의 자리를 읽는다
        else box.hidden = true;
      });
      seen.observe(box);
    }
    new MutationObserver(draw).observe(column, { childList: true });
    draw();
  }

  /* ── 그래프 화면 ── */
  const holder = document.getElementById('graph');
  if (holder) page(holder);

  async function page(holder) {
    const server = window.orbitMem, canvas = document.createElement('canvas');
    if (!server || !canvas.getContext('2d')) { document.body.classList.add('graph-off'); return; } // 까닭과 모든 기억 단추를 바로 보인다
    const words = document.getElementById('words').dataset;
    const $ = (id) => document.getElementById(id);
    const body = document.body;
    body.classList.add('graph-on'); // 자료를 기다리는 동안 밝은 화면이 번쩍이지 않게 먼저 켠다
    const data = await server.json(holder.dataset.src);
    if (!data || !data.memories.length) { body.classList.replace('graph-on', 'graph-lost'); return; } // 실패는 notice가 말한다

    canvas.setAttribute('role', 'img');
    canvas.setAttribute('aria-label', words.canvas);
    holder.prepend(canvas);

    const card = $('gcard'), search = $('gq'), count = $('gcount'), results = $('gresults');
    const dotsAt = new Map(data.memories.map((m, i) => [m.id, i]));
    const places = new Map(data.places.map((p) => [p.id, p]));
    const placeOf = (id) => data.places[data.memories[dotsAt.get(id)].in];
    const zoneKeys = (id) => [id].concat(data.places.filter((p) => p.under === id).map((p) => p.id));
    // 카드와 사이드바, 머리 줄이 가리는 만큼을 빼고 그린다(memory.css의 자리와 같은 값)
    const pad = (open) => {
      const w = window.innerWidth, h = canvas.clientHeight;
      if (w < 768) return { l: 6, r: 6, t: 58, b: open ? Math.min(h * .46, 360) : 124 };
      if (w < 1100) return { l: 20, r: open ? 340 : 20, t: 60, b: 74 };
      return { l: 272, r: open ? 372 : 20, t: 56, b: 70 };
    };
    const graph = engine(canvas, sceneOf(data), { pad, onPick: (id) => select(id || '', null) });
    window.orbitGraph.page = graph;

    function el(tag, props, ...kids) {
      const node = document.createElement(tag);
      for (const [k, v] of Object.entries(props || {})) {
        if (k === 'class') node.className = v; else if (k === 'text') node.textContent = v; else node.setAttribute(k, v);
      }
      node.append(...kids);
      return node;
    }
    function shapes(name, attrs, kids) {
      const node = document.createElementNS('http://www.w3.org/2000/svg', name);
      for (const [k, v] of Object.entries(attrs)) node.setAttribute(k, v);
      node.append(...kids);
      return node;
    }
    // 색은 그림(SVG)의 속성으로 칠한다: 보안 설정이 style 속성을 막는다
    const colorDot = (color) => shapes('svg', { class: 'gdot', viewBox: '0 0 8 8', 'aria-hidden': 'true', color }, [shapes('circle', { cx: 4, cy: 4, r: 4 }, [])]);
    const cross = () => shapes('svg', { class: 'mi', viewBox: '0 0 24 24', 'aria-hidden': 'true' }, [shapes('path', { d: 'M18 6 6 18' }, []), shapes('path', { d: 'm6 6 12 12' }, [])]);

    /* 카드 */
    let sel = '', asked = 0, opener = null;
    // from은 고른 곳이다: 목록이나 카드 안의 단추면 카드로 초점을 옮긴다. 그림을 눌렀으면 null이다. by는 닫기 단추나
    // Escape로 닫을 때의 손('keys', 'pointer')이다. 닫으면 초점은 카드를 연 자리(opener)로 돌아가고, 그림에서 연 카드처럼
    // 연 자리가 없으면 키보드로 닫았을 때만 찾기 칸으로 간다.
    function select(id, from, by) {
      sel = dotsAt.has(id) ? id : '';
      // 고른 기억은 이 이력의 at(기억 id)에 적어 둔다(app.js의 key 곁에는 이것뿐이다): 「기억 열기」로 갔다가 돌아오면 같은 카드다. 주소는 바꾸지 않는다
      history.replaceState({ ...history.state, at: sel }, '');
      const mine = ++asked;
      // 단추를 눌러도 초점을 주지 않는 브라우저에서는 닫을 때 body다
      const held = card.contains(document.activeElement) || (!!by && document.activeElement === document.body);
      graph.select(sel || null);
      body.classList.toggle('has-card', !!sel);
      card.hidden = !sel;
      if (!sel) {
        card.replaceChildren();
        const back = opener && opener.isConnected && opener.getClientRects().length ? opener : null;
        opener = null;
        if (held) { if (back) back.focus(); else if (by === 'keys') search.focus(); }
        return;
      }
      if (!from) opener = null; else if (!card.contains(from)) opener = from;
      const m = data.memories[dotsAt.get(sel)], at = placeOf(sel);
      const close = el('button', { type: 'button', class: 'ic', 'aria-label': words.close, title: words.close }, cross());
      close.addEventListener('click', (e) => select('', null, e.detail === 0 ? 'keys' : 'pointer'));
      const facts = el('div', { class: 'facts' }, el('span', { class: 'chip', lang: '' }, colorDot(at.color), at.name), close);
      const title = el('h2', { tabindex: '-1', lang: '', text: m.title });
      const more = el('div');
      card.replaceChildren(facts, el('div', { class: 'gmid' }, title, more), el('a', { class: 'button primary gopen', href: pageOf(sel), text: words.open }));
      if (from) title.focus();
      fill(sel, mine, facts, more);
    }
    // 카드의 글은 기억 하나의 화면(/memories/{id})의 것을 옮긴다
    async function fill(id, mine, facts, more) {
      const part = await server.load(pageOf(id), 'memory');
      if (mine !== asked || !part) return;
      const chips = part.querySelectorAll('.facts .chip'); // 종류, 적용 대상, 핵심·바깥 글 같은 표시, 태그의 차례다
      if (chips.length) {
        const kind = el('span', { class: 'chip plain', text: chips[0].textContent });
        const warns = [...part.querySelectorAll('.facts .chip.warn')].map((c) => el('span', { class: 'chip warn', text: c.textContent }));
        facts.firstChild.after(kind, ...warns);
      }
      const text = part.querySelector('.body');
      if (text) more.append(el('p', { class: 'gtext', lang: '', text: text.textContent }));
      const ties = [...part.querySelectorAll('.ties a')];
      if (!ties.length) { more.append(el('p', { class: 'gnone', text: words.noTies })); return; }
      const list = el('ul', { class: 'gties' });
      for (const a of ties.slice(0, 6)) {
        const other = a.id.replace(/^tie-/, ''), inGraph = dotsAt.has(other), reason = a.querySelector('span');
        // 그래프에 없는 기억(치운 것, 더 앞의 옛 기억)은 그 기억의 화면으로 간다
        const row = inGraph ? el('button', { type: 'button' }) : el('a', { href: a.getAttribute('href') });
        row.append(inGraph ? colorDot(placeOf(other).color) : el('i'), el('b', { lang: '', text: a.querySelector('b').textContent }), el('span', { text: reason ? reason.textContent : '' }));
        if (inGraph) {
          row.addEventListener('click', () => { graph.hover(null); select(other, row); });
          row.addEventListener('pointerenter', () => graph.hover(other));
          row.addEventListener('pointerleave', () => graph.hover(null));
        }
        list.append(el('li', null, row));
      }
      more.append(el('h3', { text: words.ties + ' ' + ties.length }), list);
      if (ties.length > 6) more.append(el('p', { class: 'gmore', text: words.more.replace('{n}', ties.length - 6) }));
    }

    /* 찾기. 치는 동안은 낱말이 맞는 것(near 빈 칸), Enter는 비슷한 말까지다. 늦게 온 답은 버린다. */
    let searched = 0, timer = 0;
    function clearFound() { searched++; graph.match(null); count.textContent = ''; results.replaceChildren(); }
    async function find(q, near) {
      const mine = ++searched;
      const got = await server.json(holder.dataset.find, new URLSearchParams({ q, near }));
      if (mine !== searched || !got) return; // 밀려난 찾기와 실패는 지금 것을 둔다
      const ids = got.ids.filter((id) => dotsAt.has(id));
      graph.match(new Set(ids));
      count.textContent = words.found.replace('{n}', ids.length);
      const top = ids.map((id) => data.memories[dotsAt.get(id)]).sort((a, b) => b.at - a.at).slice(0, 20);
      results.replaceChildren(...top.map((m) => {
        const row = el('button', { type: 'button' }, colorDot(data.places[m.in].color), el('span', { lang: '', text: m.title }));
        row.addEventListener('click', () => select(m.id, row));
        row.addEventListener('focus', () => graph.hover(m.id));
        row.addEventListener('blur', () => graph.hover(null));
        return el('li', null, row);
      }));
    }
    search.addEventListener('input', () => {
      clearTimeout(timer);
      if (sel) select('', null);
      const q = search.value.trim();
      if (!q) { clearFound(); return; }
      searched++; // 앞서 물은 것의 답은 이제 낡았다
      timer = setTimeout(() => find(q, ''), 250);
    });
    search.addEventListener('keydown', (e) => {
      if (e.isComposing) return;
      if (e.key === 'Enter' && search.value.trim()) { clearTimeout(timer); find(search.value.trim(), '1'); }
      else if (e.key === 'ArrowDown' && results.firstChild) { e.preventDefault(); results.querySelector('button').focus(); }
    });
    results.addEventListener('keydown', (e) => {
      if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return;
      e.preventDefault();
      const rows = [...results.querySelectorAll('button')], next = rows.indexOf(document.activeElement) + (e.key === 'ArrowDown' ? 1 : -1);
      if (next < 0) search.focus(); else if (rows[next]) rows[next].focus();
    });

    /* 적용 대상: 사이드바와 아래 단추. 누르면 그 묶음으로 다가가고 다시 누르면 모두 본다 */
    let zone = '';
    const chips = holder.querySelector('.gchips');
    const links = [...document.querySelectorAll('.menu a.place')].filter((a) => places.has(a.id.slice('place-'.length)));
    function choose(id) {
      zone = zone === id ? '' : id;
      select('', null);
      graph.focus(zone ? zoneKeys(zone) : null);
      for (const a of links) { if (a.id === 'place-' + zone) a.setAttribute('aria-current', 'true'); else a.removeAttribute('aria-current'); }
      for (const b of chips.children) b.setAttribute('aria-pressed', String(b.dataset.zone === zone));
    }
    function peeks(node, id) {
      node.addEventListener('pointerenter', (e) => { if (e.pointerType === 'mouse') graph.peek(zoneKeys(id)); });
      node.addEventListener('pointerleave', () => graph.peek(null));
    }
    for (const a of links) {
      const id = a.id.slice('place-'.length), mark = a.querySelector('svg');
      if (mark) mark.replaceWith(colorDot(places.get(id).color));
      a.removeAttribute('data-swap'); // 여기서는 화면을 갈아 끼우지 않는다
      a.addEventListener('click', (e) => {
        if (e.button || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
        e.preventDefault(); e.stopPropagation();
        choose(id);
        const drawer = document.getElementById('menu'), shut = drawer.querySelector('.close');
        if (shut.getClientRects().length && getComputedStyle(drawer).visibility === 'visible') shut.click(); // 좁은 화면의 서랍
      });
      peeks(a, id);
    }
    for (const p of data.places.filter((x) => !x.under)) {
      const b = el('button', { type: 'button', class: 'gpill', 'aria-pressed': 'false', 'data-zone': p.id }, colorDot(p.color), el('span', { lang: '', text: p.name }));
      b.addEventListener('click', () => choose(p.id));
      peeks(b, p.id);
      chips.append(b);
    }

    /* 단추 줄: 쌓인 차례, 가까이와 멀리, 모두 보기 */
    const when = $('gwhen'), day = $('gday'), play = $('gplay');
    const lang = document.documentElement.lang;
    // 날짜는 다른 화면의 때처럼 서버의 시간대로 센다. 브라우저가 그 이름을 모르면 지금의 차이만큼 옮겨 센다.
    let tz = words.tz, shift = 0;
    try { new Intl.DateTimeFormat(lang, { timeZone: tz }); } catch { tz = 'UTC'; shift = Number(words.tzOffset) * 60000; }
    const inZone = (language, parts, ms) => new Intl.DateTimeFormat(language, { timeZone: tz, ...parts }).format(ms + shift);
    const yearOf = (ms) => inZone('en', { year: 'numeric' }, ms), thisYear = yearOf(Date.now());
    const dayOf = (ms) => inZone(lang, { month: 'long', day: 'numeric', ...(yearOf(ms) === thisYear ? {} : { year: 'numeric' }) }, ms);
    function scrub(v) {
      const n = graph.cut(v / 1000);
      when.value = v;
      $('gfill').setAttribute('width', v);
      const text = v >= 1000 || !n ? words.today : dayOf(n.born);
      day.value = text;
      when.setAttribute('aria-valuetext', text);
    }
    let playing = 0;
    function run(on) {
      cancelAnimationFrame(playing); playing = 0;
      play.classList.toggle('playing', on);
      play.setAttribute('aria-label', on ? words.pause : words.play); play.title = on ? words.pause : words.play;
      if (!on) return;
      let v = Number(when.value); if (v >= 1000) v = 0;
      let was = performance.now();
      const step = (now) => { v = Math.min(1000, v + Math.max(0, now - was) / 9); was = now; scrub(Math.round(v)); if (v < 1000) playing = requestAnimationFrame(step); else run(false); };
      playing = requestAnimationFrame(step);
    }
    play.addEventListener('click', () => run(!playing));
    when.addEventListener('input', () => { run(false); scrub(Number(when.value)); });
    $('gout').addEventListener('click', () => graph.zoom(.7));
    $('gin').addEventListener('click', () => graph.zoom(1.45));
    function reset() {
      if (zone) choose(zone); else select('', null);
      graph.fit();
    }
    $('gfit').addEventListener('click', reset);
    document.addEventListener('keydown', (e) => {
      if (e.key !== 'Escape' || e.isComposing) return;
      if (e.target === search && search.value) return; // 찾는 칸의 Escape는 말을 지운다
      if (sel) select('', null, 'keys'); else reset();
    });
    // 「그래프에서 보기」(?at=)로 왔으면 그 기억을 고른다. 돌아온 화면이면 고르고 있던 것이다. 그래프에 없는 id(남의 것, 없는 것)는
    // 아무것도 고르지 않는다
    const at = history.state?.at ?? new URLSearchParams(location.search).get('at');
    if (at && dotsAt.has(at)) select(at, null);
    // 자료를 기다리는 동안 친 찾는 말과, 브라우저가 되살린 시간 막대를 화면에 맞춘다
    if (search.value.trim()) search.dispatchEvent(new Event('input'));
    if (Number(when.value) < 1000) scrub(Number(when.value));
  }
})();
