import * as pdfjs from './pdfjs/pdf.min.mjs';
pdfjs.GlobalWorkerOptions.workerSrc = 'pdfjs/pdf.worker.min.mjs';

const $ = s => document.querySelector(s), $$ = s => [...document.querySelectorAll(s)];
const esc = s => String(s ?? '').replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]));
const H = { 'X-Epson-Tlac': '1' };
async function api(path, o = {}) {
  let r;
  try { r = await fetch('api/' + path, { ...o, headers: { ...H, ...o.headers } }); }
  catch (e) { if (e.name === 'AbortError') throw e; throw Object.assign(new Error('Aplikácia na počítači nebeží. Spusti ju znova.'), { app: true }); }
  if (!r.ok) throw new Error((await r.json().catch(() => ({}))).error || 'Neznáma chyba ' + r.status);
  return o.blob ? r.blob() : r.json();
}
const post = (p, body, o = {}) => api(p, { method: 'POST', body, ...o });
const q = o => new URLSearchParams(o).toString();
const store = { get(k) { try { return localStorage.getItem(k); } catch { return null; } }, set(k, v) { try { localStorage.setItem(k, v); } catch {} } };

/* ---------- navigácia ---------- */
let tab = 'spojenie', touched = false;
function go(t) {
  tab = t;
  for (const s of $$('main>section')) s.hidden = s.id !== t;
  for (const b of $$('nav button')) b.dataset.go === t ? b.setAttribute('aria-current', 'page') : b.removeAttribute('aria-current');
  if (t === 'tlac') draw();
  if (t === 'sken') loadScanner();
  if (t === 'pasiky') stripes();
}
document.addEventListener('click', e => { const b = e.target.closest('[data-go]'); if (b) { touched = true; go(b.dataset.go); scrollTo(0, 0); } });

/* ---------- spojenie ---------- */
let P = null, C = null, state = 'wait', busy = 0, guide = '', sig = '', ipMsg = '', info = {};
const REASON = [['media-empty', 'Došiel papier. Doplň ho do zásobníka.'], ['media-needed', 'Vlož papier do zásobníka.'], ['media-jam', 'Zasekol sa papier. Vyber ho a stlač tlačidlo na tlačiarni.'],
  ['cover-open', 'Otvorený kryt. Zatvor ho.'], ['door-open', 'Otvorený kryt. Zatvor ho.'], ['marker-supply-empty', 'Skontroluj hladinu atramentu v nádržkách.'], ['marker-supply-low', 'Atrament dochádza, pozri nádržky.'],
  ['marker-waste-full', 'Odpadová nádržka je plná, treba servis.'], ['marker-waste-almost-full', 'Odpadová nádržka je takmer plná.'], ['paused', 'Tlačiareň je pozastavená.']];
function condition(p) {
  const r = (p.reasons || []).join(' ');
  for (const [k, t] of REASON) if (r.includes(k)) return { text: t, warn: true };
  if (p.state === 4) return { text: 'Práve tlačí.' };
  if (p.state === 5) return { text: 'Tlačiareň hlási chybu. Pozri kontrolky na nej.', warn: true };
  return { text: 'Pripravená tlačiť.' };
}
const ok = () => state === 'ok';
function pill() {
  const b = $('#pill'), c = P && condition(P);
  b.className = 'pill ' + (ok() ? (c.warn ? 'bad' : 'ok') : state);
  b.lastChild.textContent = ok() ? (c.warn ? c.text : 'Pripojená · ' + c.text.replace('.', '')) : state === 'app' ? 'Aplikácia na počítači nebeží' : state === 'wait' ? 'Hľadám tlačiareň…' : 'Tlačiareň nie je pripojená';
  if (state === 'app') b.className = 'pill bad';
}
function paint(extra = '') {
  pill();
  const s = JSON.stringify([state, P, C && [C.net, C.ssid, C.candidates], guide, extra, busy]);
  if (s === sig) return; sig = s;
  const typed = $('form.ip input')?.value, had = document.activeElement?.matches?.('form.ip input');
  let h = '';
  if (state === 'app') h = `<div class="hero bad"><h1>Aplikácia na počítači nebeží.</h1><p>Zapni počítač a spusti na ňom program Tlačiareň. Táto stránka sa potom pripojí sama.</p></div>`;
  else if (ok()) {
    const c = condition(P), lv = (P.inks || []).filter(i => i.level >= 0 && i.level <= 100);
    h = `<div class="hero ${c.warn ? 'bad' : 'ok'}"><h1>${c.warn ? 'Je pripojená, ale niečo potrebuje.' : 'Tlačiareň je pripojená.'}</h1><p>${esc(c.text)}</p><p>${esc(P.name)} · ${esc(P.ip)}</p>${lv.length ? `<p>Atrament: ${lv.map(i => esc(i.name) + ' ' + i.level + ' %').join(', ')}</p>` : ''}
    <div class="row"><button class="btn" data-a="check">Overiť spojenie</button><button class="btn quiet" data-a="test">Vytlačiť skúšobnú stranu</button></div><p class="job">${extra}</p></div>`;
  } else if (state === 'wait') h = `<div class="hero"><h1>Hľadám tlačiareň…</h1><p>Prehľadávam domácu sieť. Trvá to pár sekúnd.</p></div>`;
  else h = `<div class="hero bad"><h1>Tlačiareň nevidím.</h1><p>Vyber nižšie, čo na nej svieti, a prevediem ťa pripojením. Medzitým ju stále hľadám a pripojím sa sám, len čo sa ozve.</p><button class="btn" data-a="check">${busy ? 'Hľadám…' : 'Hľadať teraz'}</button></div>`;
  $('#conn').innerHTML = h;
  $('#guide').innerHTML = state === 'bad' ? guideHTML() : '';
  const i = $('form.ip input'); if (i) { $('#ipErr').textContent = ipMsg; if (typed) i.value = typed; if (had) i.focus(); }
}
const back = '<button class="btn quiet" data-g="">Späť na výber</button>';
const ipForm = '<form class="ip"><input name="ip" inputmode="decimal" placeholder="192.168.1.50" aria-label="IP adresa tlačiarne" autocomplete="off"><button class="btn">Pripojiť</button></form><span class="err" id="ipErr" role="alert"></span>';
const CODES = [
  ['E-1', 'Sieťové zariadenie je vypnuté alebo má tlačiareň vypnutú Wi‑Fi. Zapni router a pripoj tlačiareň znova.', 'wps'],
  ['E-2, E-3, E-7', 'Tlačiareň nenašla tvoju Wi‑Fi alebo nesedí heslo. Reštartuj router, daj tlačiareň bližšie a pripoj ju znova. Názov Wi‑Fi nesmie obsahovať diakritiku.', 'wps'],
  ['E-5', 'Router používa zabezpečenie, ktoré tlačiareň nepozná. Nastav na routeri WPA2.', ''],
  ['E-6', 'Router tlačiareň blokuje (filter MAC adries), alebo je naň pripojených priveľa zariadení.', ''],
  ['E-8, E-10, E-11, E-12', 'Nesedí IP adresa. Reštartuj router a skontroluj, že má zapnuté DHCP.', 'net'],
  ['E-9, E-13', 'Tlačiareň je na Wi‑Fi, ale nevidí iné zariadenia. Reštartuj router a skontroluj, že počítač je na tej istej sieti.', 'net']];
function guideHTML() {
  const net = C?.net || [], n0 = net.find(n => !n.vpn), cands = C?.candidates || [];
  const facts = `<ul class="checks"><li><b>${n0 ? '✓' : '✕'}</b>${n0 ? `Počítač je v sieti${C.ssid ? ' ' + esc(C.ssid) : ''} (${esc(n0.ip)})` : 'Počítač nie je v žiadnej domácej sieti. Najprv ho pripoj na Wi‑Fi.'}</li>${C?.vpn ? '<li><b>!</b>Na počítači môže bežať VPN. Vypni ju, často skrýva tlačiareň.</li>' : ''}</ul>`;
  let h = '';
  if (cands.length) h += `<div class="card"><div><h2>V sieti som našiel tieto tlačiarne</h2>${cands.map(c => `<div class="row"><span>${esc(c.name)} · ${esc(c.ip)}</span><button class="btn quiet" data-use="${esc(c.ip)}">Použiť</button></div>`).join('')}</div></div>`;
  if (!guide) return h + `<h2>Čo svieti na tlačiarni?</h2><div class="pick">
    <button data-g="power"><span class="lights"><i></i><i></i><i></i></span>Nesvieti vôbec nič</button>
    <button data-g="wps"><span class="lights"><i class="on"></i><i></i><i></i></span>Je zapnutá, ale kontrolka Wi‑Fi nesvieti alebo kontrolky blikajú</button>
    <button data-g="net"><span class="lights"><i class="on"></i><i class="on"></i><i></i></span>Kontrolka Wi‑Fi svieti</button></div>
    ${facts}<div><button class="link" data-g="codes">Mám vytlačený report s kódom E‑…</button></div>`;
  if (guide === 'power') h += `<h2>Zapni tlačiareň</h2><ol class="steps"><li><div>Skontroluj kábel a stlač tlačidlo napájania.</div></li><li><div>Počkaj, kým prestane blikať kontrolka napájania.<small>Ak bola na tejto Wi‑Fi už predtým, pripojí sa sama a táto stránka sa zmení na zelenú.</small></div></li><li><div>Zapnutá je, ale stále ju nevidím?<button class="btn" data-g="wps">Pripojiť k Wi‑Fi</button></div></li></ol>`;
  if (guide === 'wps') h += `<h2>Pripoj ju k Wi‑Fi dvoma tlačidlami</h2><ol class="steps">
    <li><div>Na routeri podrž tlačidlo WPS, kým nezačne blikať jeho kontrolka.</div></li>
    <li><div>Hneď potom na tlačiarni podrž tlačidlo so symbolom Wi‑Fi aspoň 5 sekúnd. Pusti ho, keď začnú dve kontrolky blikať striedavo.<span class="lights"><i class="bl"></i><i class="bl2"></i></span></div></li>
    <li><div>Počkaj, kým kontrolka Wi‑Fi zostane svietiť. Ja medzitým hľadám a ozvem sa sám.<small>Ak dve kontrolky blikajú naraz, nepodarilo sa to. Stlač tlačidlo Wi‑Fi, daj tlačiareň bližšie k routeru, reštartuj ho a skús to znova.</small></div></li></ol>
    <div class="row"><button class="btn quiet" data-g="nowps">Router nemá tlačidlo WPS</button></div>`;
  if (guide === 'nowps') h += `<h2>Bez tlačidla WPS</h2><ol class="steps"><li><div>Pozri do nastavení routera alebo do jeho aplikácie. Mnohé majú WPS ako tlačidlo tam.<button class="btn quiet" data-g="wps">Našiel som ho</button></div></li>
    <li><div>Ak WPS naozaj nemá, treba tlačiarni raz zadať heslo k Wi‑Fi. L3270 nemá displej, takže to ide len cez mobilnú aplikáciu Epson Smart Panel.<small>Použi ju iba na pripojenie k Wi‑Fi, potom ju môžeš zmazať. Vyber sieť 2,4 GHz, sieť 5 GHz tlačiareň nepodporuje.</small></div></li></ol>`;
  if (guide === 'net') h += `<h2>Tlačiareň je na Wi‑Fi, len sa nevidia</h2>${facts}<ol class="steps">
    <li><div>Skontroluj, že počítač je na tej istej Wi‑Fi ako tlačiareň, nie na sieti pre hostí.<small>Tlačiareň vie len 2,4 GHz. Počítač môže byť na 5 GHz, ak ide o ten istý router.</small></div></li>
    <li><div>Vypni router, počkaj 10 sekúnd a zapni ho. Potom vypni a zapni aj tlačiareň.</div></li>
    <li><div>Stále nič? Vlož papier a podrž na tlačiarni tlačidlo sieťového reportu aspoň 7 sekúnd. Na vytlačenom hárku nájdi IP adresu a napíš ju sem.${ipForm}</div></li></ol>
    <div><button class="link" data-g="wps">Pripojiť ju k Wi‑Fi odznova</button></div>`;
  if (guide === 'codes') h += `<h2>Ktorý kód je na reporte?</h2><ul class="steps codes">${CODES.map(c => `<li style="grid-template-columns:1fr"><div><h2>${c[0]}</h2>${c[1]}${c[2] ? `<button class="btn quiet" data-g="${c[2]}">Ukáž postup</button>` : ''}</div></li>`).join('')}</ul>`;
  return h + `<div>${back}</div>`;
}
let looking = null;
function connect() { return looking ||= doConnect().finally(() => { looking = null; }); }
async function doConnect() {
  busy = 1; paint();
  try {
    const was = state; C = await api('connect'); busy = 0;
    if (C.printer) { P = C.printer; state = 'ok'; guide = ''; if (was !== 'ok' && !touched && tab === 'spojenie' && was === 'wait') go('tlac'); }
    else { P = null; state = 'bad'; }
  } catch (e) { busy = 0; state = e.app ? 'app' : 'bad'; }
  paint();
}
async function tick() {
  if (!document.hidden && !sending) {
    if (ok()) {
      try { P = await api('status?' + q({ ip: P.ip })); paint($('#conn .job')?.innerHTML); }
      catch (e) { if (e.app) { state = 'app'; paint(); } else await connect(); }
    } else await connect();
  }
  setTimeout(tick, ok() ? 8000 : 5000);
}
async function check() {
  if (!ok()) { state = 'wait'; paint(); return connect(); }
  paint('Overujem…');
  const t = performance.now();
  try { P = await api('status?' + q({ ip: P.ip })); paint(`Odpovedala za ${Math.round(performance.now() - t)} ms. Spojenie je v poriadku.`); }
  catch { state = 'wait'; paint(); await connect(); }
}
$('#spojenie').addEventListener('click', async e => {
  const b = e.target.closest('button'); if (!b) return;
  if ('g' in b.dataset) { guide = b.dataset.g; paint(); $('#guide').scrollIntoView({ block: 'start' }); }
  if (b.dataset.a === 'check') check();
  if (b.dataset.a === 'test') printPages([testPage()], { paper: 'A4', media: 'plain', quality: '1', mono: '0', fit: 'actual', copies: 1 }, 'Skúšobná strana', $('#conn .job'), b);
  if (b.dataset.use) use(b.dataset.use).catch(() => {});
});
async function use(ip) { P = await api('status?' + q({ ip, save: 1 })); state = 'ok'; guide = ''; paint(); }
$('#spojenie').addEventListener('submit', async e => {
  e.preventDefault(); const er = m => { ipMsg = m; const n = $('#ipErr'); if (n) n.textContent = m; }; er('Skúšam…');
  try { await use(new FormData(e.target).get('ip').trim()); ipMsg = ''; } catch (x) { er(x.message); }
});
$('#quit').onclick = async () => { if (!$('#quit').dataset.sure) { $('#quit').dataset.sure = 1; $('#quit').textContent = 'Naozaj vypnúť? Telefóny potom nebudú tlačiť.'; return; } await post('quit').catch(() => {}); state = 'app'; paint(); };

/* ---------- papier a rozloženie (body 360 dpi) ---------- */
const PAPER = { A4: [2976, 4209, 42, 42, 2892, 4125], A5: [2098, 2976, 42, 42, 2014, 2892], A6: [1488, 2098, 42, 42, 1404, 2014], Letter: [3060, 3960, 42, 42, 2976, 3876], '10x15': [1440, 2160, 42, 42, 1356, 2076], '10x15bl': [1440, 2160, -42, -36, 1512, 2272] };
function place(src, paper, fit) {
  const [W, Hh, top, left, AW, AH] = PAPER[paper], rot = src.w > src.h, sw = rot ? src.h : src.w, sh = rot ? src.w : src.h;
  const s = fit === 'actual' ? 1 : fit === 'fill' ? Math.max(AW / sw, AH / sh) : Math.min(AW / sw, AH / sh);
  const cx = fit === 'actual' ? W / 2 - left : AW / 2, cy = fit === 'actual' ? Hh / 2 - top : AH / 2;
  return { rot, w: src.w * s, h: src.h * s, cx, cy, AW, AH };
}
async function render(src, o, k) {
  const p = place(src, o.paper, o.fit), c = document.createElement('canvas');
  c.width = Math.round(p.AW * k); c.height = Math.round(p.AH * k);
  const g = c.getContext('2d', { willReadFrequently: k === 1 });
  g.fillStyle = '#fff'; g.fillRect(0, 0, c.width, c.height);
  const im = await src.image(p.w * k, p.h * k);
  g.imageSmoothingQuality = 'high'; g.translate(p.cx * k, p.cy * k); if (p.rot) g.rotate(Math.PI / 2);
  g.drawImage(im, -p.w * k / 2, -p.h * k / 2, p.w * k, p.h * k);
  if (im.release) { im.width = im.height = 0; }
  return c;
}
let pages = [], cur = 0, docName = '';
const loadImg = blob => new Promise((res, rej) => { const i = new Image(); i.onload = () => res(i); i.onerror = () => rej(new Error('Obrázok sa nedá otvoriť.')); i.src = URL.createObjectURL(blob); });
const imgSrc = (i, dpi = 300) => ({ w: (i.naturalWidth || i.width) * 360 / dpi, h: (i.naturalHeight || i.height) * 360 / dpi, image: async () => i });
async function openFile(f) {
  const head = new TextDecoder('latin1').decode(await f.slice(0, 1024).arrayBuffer());
  if (head.includes('%PDF')) {
    let doc;
    try { doc = await pdfjs.getDocument({ data: await f.arrayBuffer(), cMapUrl: 'pdfjs/cmaps/', cMapPacked: true, standardFontDataUrl: 'pdfjs/standard_fonts/' }).promise; }
    catch (e) { throw new Error(e.name === 'PasswordException' ? `${f.name} je chránený heslom.` : `${f.name} sa nedá otvoriť.`); }
    const out = [];
    for (let n = 1; n <= doc.numPages; n++) {
      const pg = await doc.getPage(n), v = pg.getViewport({ scale: 1 });
      out.push({ w: v.width * 5, h: v.height * 5, async image(w) {
        const vp = pg.getViewport({ scale: Math.min(w / v.width, Math.sqrt(16e6 / (v.width * v.height))) }), c = document.createElement('canvas');
        c.width = Math.max(1, Math.round(vp.width)); c.height = Math.max(1, Math.round(vp.height)); c.release = true;
        await pg.render({ canvasContext: c.getContext('2d'), viewport: vp, intent: 'print' }).promise; return c;
      } });
    }
    return out;
  }
  if (/\.ai$/i.test(f.name)) throw new Error(`${f.name}: v Illustratore ho ulož s voľbou „Vytvoriť súbor kompatibilný s PDF“.`);
  try { return [imgSrc(await loadImg(f))]; } catch { throw new Error(`${f.name} nie je PDF ani obrázok. Ulož ho ako PDF.`); }
}
async function addFiles(fs) {
  const j = $('#opts .job'); j.textContent = '';
  for (const f of fs) try { pages.push(...await openFile(f)); docName ||= f.name; } catch (e) { j.innerHTML = `<span class="err">${esc(e.message)}</span>`; }
  $('#file').value = $('#file2').value = ''; draw();
}
const F = f => Object.fromEntries(new FormData(f));
let drawing = 0;
async function draw() {
  $('#drop').hidden = pages.length > 0; $('#view').hidden = !pages.length; $('#print').disabled = !pages.length;
  $('#rangeL').hidden = pages.length < 2;
  if (!pages.length || tab !== 'tlac') return;
  cur = Math.min(cur, pages.length - 1);
  const me = ++drawing, o = F($('#opts')), [W, Hh, top, left, AW, AH] = PAPER[o.paper];
  const room = $('.stage').clientWidth - 40, k = Math.min(room / W, Math.max(320, innerHeight * .62) / Hh), d = Math.min(devicePixelRatio || 1, 2);
  $('#pno').textContent = `${cur + 1} / ${pages.length}`;
  const c = await render(pages[cur], o, k * d); if (me !== drawing) return;
  const pv = $('#pv'), g = pv.getContext('2d'); pv.width = W * k * d; pv.height = Hh * k * d; pv.style.width = W * k + 'px'; pv.style.height = Hh * k + 'px';
  g.filter = o.mono === '1' ? 'grayscale(1)' : 'none'; g.fillStyle = '#fff'; g.fillRect(0, 0, pv.width, pv.height); g.drawImage(c, left * k * d, top * k * d);
  const a = $('#area'); a.hidden = top < 0; a.style.cssText = `left:${left * k}px;top:${top * k}px;width:${AW * k}px;height:${AH * k}px`;
}
$('#file').onchange = $('#file2').onchange = e => addFiles([...e.target.files]);
$('#prev').onclick = () => { cur = Math.max(0, cur - 1); draw(); }; $('#next').onclick = () => { cur = Math.min(pages.length - 1, cur + 1); draw(); };
$('#clear').onclick = () => { pages = []; cur = 0; docName = ''; $('#opts [name=range]').value = ''; draw(); };
$('#opts').addEventListener('input', () => { draw(); const o = F($('#opts')); delete o.range; delete o.copies; store.set('tlac', JSON.stringify(o)); });
addEventListener('resize', () => draw());
addEventListener('dragover', e => { e.preventDefault(); $('#drop').classList.add('over'); });
addEventListener('dragleave', e => { if (!e.relatedTarget) $('#drop').classList.remove('over'); });
addEventListener('drop', e => { e.preventDefault(); $('#drop').classList.remove('over'); if (e.dataTransfer.files.length) { touched = true; go('tlac'); addFiles([...e.dataTransfer.files]); } });
addEventListener('paste', e => { const f = [...e.clipboardData.files]; if (f.length) { touched = true; go('tlac'); addFiles(f); } });

/* ---------- tlač ---------- */
let sending = false;
const need = el => { if (ok()) return true; el.innerHTML = '<span class="err">Tlačiareň nie je pripojená.</span><button type="button" class="btn quiet" data-go="spojenie">Pripojiť</button>'; return false; };
async function gz(buf) {
  if (info.local || !window.CompressionStream) return { body: buf, headers: {} };
  return { body: await new Response(new Blob([buf]).stream().pipeThrough(new CompressionStream('gzip'))).blob(), headers: { 'Content-Encoding': 'gzip' } };
}
async function printPages(list, o, title, el, btn) {
  if (sending || !need(el)) return;
  sending = true; btn.disabled = true; let id, stop = false;
  const say = (t, v) => { el.innerHTML = `<span>${esc(t)}</span>${v === undefined ? '' : `<progress max="1" value="${v}"></progress><button type="button" class="link">Zrušiť tlač</button>`}`; const b = el.querySelector('.link'); if (b) b.onclick = () => { stop = true; if (id) post(`job/${id}/cancel`).catch(() => {}); }; };
  try {
    id = (await post('job')).id;
    for (let i = 0; i < list.length; i++) {
      say(`Pripravujem stranu ${i + 1} z ${list.length}…`, i / list.length * .5);
      const c = await render(list[i], o, 1), d = c.getContext('2d').getImageData(0, 0, c.width, c.height).data.buffer; c.width = c.height = 0;
      const z = await gz(d);
      await post(`job/${id}/page?` + q({ paper: o.paper, mono: o.mono }), z.body, { headers: z.headers });
      if (stop) throw new Error('Tlač je zrušená.');
    }
    const n = Math.min(99, Math.max(1, parseInt(o.copies) || 1));
    await post(`job/${id}/send?` + q({ ip: P.ip, paper: o.paper, media: o.media, quality: o.quality, mono: o.mono, uni: o.uni || 0, copies: n, title }));
    for (;;) {
      const s = await api('job/' + id);
      if (s.state === 'done') { say('Odoslané, tlačiareň tlačí.'); break; }
      if (s.state === 'canceled') { say('Tlač je zrušená. Rozrobenú stranu môže tlačiareň ešte vysunúť.'); break; }
      if (s.state === 'error') throw new Error('Nepodarilo sa vytlačiť: ' + s.error);
      if (!stop) say('Posielam do tlačiarne…', .5 + s.sent / s.total * .5);
      await new Promise(r => setTimeout(r, 500));
    }
  } catch (e) { el.innerHTML = `<span class="err">${esc(e.message)}</span>`; }
  sending = false; btn.disabled = false;
}
function range(t, n) {
  if (!t?.trim()) return [...Array(n).keys()];
  const out = [];
  for (const x of t.split(/[,;]/)) {
    const m = x.trim().match(/^(\d+)(?:\s*[-–]\s*(\d+))?$/); if (!m) throw new Error('Strany napíš napríklad takto: 1-3, 5');
    const a = +m[1], b = +(m[2] || m[1]); if (a < 1 || b > n || a > b) throw new Error(`Dokument má strany 1 až ${n}.`);
    for (let i = a; i <= b; i++) out.push(i - 1);
  }
  return out;
}
$('#opts').onsubmit = e => {
  e.preventDefault(); const o = F($('#opts')), el = $('#opts .job');
  try { printPages(range(o.range, pages.length).map(i => pages[i]), o, docName, el, $('#print')); } catch (x) { el.innerHTML = `<span class="err">${esc(x.message)}</span>`; }
};
function testPage() {
  const c = document.createElement('canvas'); c.width = 2976; c.height = 4209; const g = c.getContext('2d');
  g.fillStyle = '#fff'; g.fillRect(0, 0, 2976, 4209); g.fillStyle = '#222'; g.font = '500 260px "Barlow Condensed",sans-serif'; g.fillText('Tlačiareň funguje.', 260, 560);
  g.font = '500 90px "Barlow Condensed",sans-serif'; g.fillText(`${P.name} · ${P.ip} · ${new Date().toLocaleString('sk')}`, 260, 740);
  ['#00aeef', '#ec008c', '#fff200', '#111111'].forEach((k, i) => { g.fillStyle = k; g.beginPath(); g.roundRect(260 + i * 620, 960, 560, 560, 90); g.fill(); });
  for (let x = 0; x < 2420; x++) { const v = Math.round(x / 2420 * 255); g.fillStyle = `rgb(${v},${v},${v})`; g.fillRect(260 + x, 1640, 1, 240); }
  return { w: 2976, h: 4209, image: async () => c };
}

/* ---------- skenovanie ---------- */
let S = null, scans = [];
async function loadScanner() {
  if (S || !ok()) return S;
  const s = await api('scanner?' + q({ ip: P.ip })).catch(() => null);
  if (s) { S = s; const l = [150, 200, 300, 600, 1200].filter(v => s.res.includes(v)), r = l.length ? l : s.res; $('#scanOpts [name=dpi]').innerHTML = r.map(v => `<option value="${v}"${v === 300 ? ' selected' : ''}>${v} dpi</option>`).join(''); }
  return S;
}
async function scan(size, dpi, gray, signal) {
  const [w, h] = size.split('x');
  let b = await post('scan?' + q({ ip: P.ip, w, h, dpi, gray }), null, { blob: true, signal }), i = await loadImg(b);
  if (b.type !== 'image/jpeg') { const c = document.createElement('canvas'); c.width = i.naturalWidth; c.height = i.naturalHeight; c.getContext('2d').drawImage(i, 0, 0); b = await new Promise(r => c.toBlob(r, 'image/jpeg', .93)); i = await loadImg(b); }
  return { blob: b, img: i, dpi: +dpi, w: i.naturalWidth, h: i.naturalHeight };
}
async function scanning(el, btn, fn) {
  if (sending || !need(el)) return;
  sending = true; btn.disabled = true; const ac = new AbortController(), t = Date.now();
  const say = () => { el.firstChild.firstChild.textContent = `Skenujem… ${Math.round((Date.now() - t) / 1000)} s`; };
  el.innerHTML = '<div><span></span> <button type="button" class="link">Zrušiť</button></div>'; el.querySelector('button').onclick = () => ac.abort(); say(); const iv = setInterval(say, 1000);
  let r; try { r = await fn(ac.signal); el.textContent = ''; } catch (e) { el.innerHTML = `<span class="err">${esc(e.name === 'AbortError' ? 'Skenovanie je zrušené.' : e.message)}</span>`; }
  clearInterval(iv); sending = false; btn.disabled = false; return r;
}
const stamp = () => { const d = new Date(), p = n => String(n).padStart(2, '0'); return `sken-${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}-${p(d.getHours())}${p(d.getMinutes())}`; };
function tray() {
  $('#save').hidden = !scans.length; const n = $('#save [name=name]'); if (scans.length && !n.value) n.value = stamp();
  $('#tray').innerHTML = scans.length ? scans.map((s, i) => `<figure><img src="${s.img.src}" alt="Sken ${i + 1}"><button type="button" class="link" data-del="${i}">Odstrániť</button></figure>`).join('') : '<p class="empty">Polož predlohu na sklo a stlač Skenovať. Ďalšie strany sa pridajú sem.</p>';
}
$('#tray').onclick = e => { const b = e.target.closest('[data-del]'); if (b) { scans.splice(+b.dataset.del, 1); if (!scans.length) $('#save [name=name]').value = ''; tray(); } };
$('#scanOpts').onsubmit = async e => {
  e.preventDefault(); const el = $('#scanOpts .job'), btn = e.target.querySelector('.main'); if (e.submitter && e.submitter !== btn) return;
  const r = await scanning(el, btn, async sg => { await loadScanner(); const o = F(e.target); return scan(o.size, o.dpi, o.gray, sg); }); if (r) { scans.push(r); tray(); }
};
function dl(b, n) { const a = document.createElement('a'); a.href = URL.createObjectURL(b); a.download = n; document.body.append(a); a.click(); a.remove(); setTimeout(() => URL.revokeObjectURL(a.href), 6e4); }
const fname = () => ($('#save [name=name]').value.trim() || stamp()).replace(/[\\/:*?"<>|]/g, '-');
$('#saveJpg').onclick = () => scans.forEach((s, i) => setTimeout(() => dl(s.blob, fname() + (scans.length > 1 ? '-' + (i + 1) : '') + '.jpg'), i * 400));
$('#savePdf').onclick = async () => dl(await pdfOf(scans), fname() + '.pdf');
async function pdfOf(list) {
  const enc = new TextEncoder(), parts = [], off = []; let len = 0;
  const put = x => { const b = typeof x === 'string' ? enc.encode(x) : x; parts.push(b); len += b.length; }, obj = (n, f) => { off[n] = len; put(n + ' 0 obj\n'); f(); put('\nendobj\n'); };
  put('%PDF-1.4\n'); obj(1, () => put('<</Type/Catalog/Pages 2 0 R>>'));
  obj(2, () => put(`<</Type/Pages/Count ${list.length}/Kids[${list.map((_, i) => 3 + i * 3 + ' 0 R').join(' ')}]>>`));
  for (let i = 0; i < list.length; i++) {
    const s = list[i], n = 3 + i * 3, W = (s.w * 72 / s.dpi).toFixed(2), Hh = (s.h * 72 / s.dpi).toFixed(2), d = new Uint8Array(await s.blob.arrayBuffer()), c = `q ${W} 0 0 ${Hh} 0 0 cm /I Do Q`;
    let comp = 3; for (let p = 2; p < d.length - 9 && d[p] === 255;) { const m = d[p + 1]; if (m >= 0xc0 && m <= 0xc2) { comp = d[p + 9]; break; } p += 2 + (d[p + 2] << 8 | d[p + 3]); }
    obj(n, () => put(`<</Type/Page/Parent 2 0 R/MediaBox[0 0 ${W} ${Hh}]/Resources<</XObject<</I ${n + 2} 0 R>>>>/Contents ${n + 1} 0 R>>`));
    obj(n + 1, () => put(`<</Length ${c.length}>>stream\n${c}\nendstream`));
    obj(n + 2, () => { put(`<</Type/XObject/Subtype/Image/Width ${s.w}/Height ${s.h}/ColorSpace/Device${comp === 1 ? 'Gray' : 'RGB'}/BitsPerComponent 8/Filter/DCTDecode/Length ${d.length}>>stream\n`); put(d); put('\nendstream'); });
  }
  const x = len, n = off.length; put(`xref\n0 ${n}\n0000000000 65535 f \n` + off.slice(1).map(o => String(o).padStart(10, '0') + ' 00000 n \n').join('') + `trailer<</Size ${n}/Root 1 0 R>>\nstartxref\n${x}\n%%EOF`);
  return new Blob(parts, { type: 'application/pdf' });
}
$('#copyOpts').onsubmit = async e => {
  e.preventDefault(); const o = F(e.target), el = e.target.querySelector('.job'), btn = e.target.querySelector('.main');
  const r = await scanning(el, btn, async sg => { const s = await loadScanner(), d = s ? s.res.reduce((a, b) => Math.abs(b - 300) < Math.abs(a - 300) ? b : a) : 300; return scan('8268x11693', d, o.mono, sg); });
  if (r) printPages([imgSrc(r.img, r.dpi)], { paper: 'A4', media: 'plain', quality: calm() ? '2' : '1', uni: calm() ? 1 : 0, mono: o.mono, fit: 'actual', copies: o.copies }, 'Kópia', el, btn);
};

/* ---------- pásiky ---------- */
const calm = () => $('#opts').elements.uni.checked;
$('#opts').elements.uni.addEventListener('change', e => { if (e.target.checked) $('#opts').elements.quality.value = '2'; });
let step = '', wait = 0, note = '';
let rounds = JSON.parse(store.get('cistenie') || '[]').filter(t => Date.now() - t < 12 * 36e5);
const noz = bad => { let l = ''; ['#222', '#00aeef', '#ec008c', '#e5c800'].forEach((c, k) => { for (let i = 0; i < 12; i++) if (!bad || ![[3, 4, 9], [6], [1, 2, 7, 10], [5]][k].includes(i)) l += `<path d="M${12 + k * 70 + i * 4.6} ${14 + i * 8}h9" stroke="${c}" stroke-width="2.4"/>`; }); return `<svg class="noz" viewBox="0 0 290 120" aria-hidden="true">${l}</svg>`; };
function stripes() {
  const left = Math.ceil((wait - Date.now()) / 1000), many = rounds.length >= 3;
  let h = '';
  const patt = `<button class="btn main" data-s="nozzle" ${left > 0 ? 'disabled' : ''}>${left > 0 ? `Hlava sa čistí, počkaj ${left} s` : 'Vytlačiť kontrolný vzor'}</button>`;
  if (!step) h = `<div class="hero"><h1>Tlačí s pásikmi?</h1><p>Najčastejšie sú upchaté dýzy v hlave. Vlož obyčajný papier A4 a vytlač kontrolný vzor. Podľa neho zistíme, čo ďalej.</p>${patt}<p class="job">${note}</p></div>`;
  if (step === 'look') h = `<div class="hero"><h1>Ako vyzerá vzor?</h1><p>Tlač môže chvíľu trvať. Potom si čiary pozri zblízka.</p><p class="job">${note}</p></div><div class="pick two"><button data-s="bad">${noz(1)}Niektoré čiary chýbajú alebo sú slabé</button><button data-s="good">${noz(0)}Všetky čiary sú celé</button></div>`;
  if (step === 'bad' && !many) h = `<div class="hero bad"><h1>Dýzy sú upchaté.</h1><p>Pozri nádržky, či je v každej dosť atramentu. Potom vyčisti hlavu. Trvá to pár minút a spotrebuje trochu atramentu. Tlačiareň zatiaľ nevypínaj ani neotváraj.</p><p>Čistenie ${rounds.length + 1} z 3</p><button class="btn main" data-s="clean">Vyčistiť hlavu</button><p class="job">${note}</p></div>`;
  if (step === 'bad' && many) h = `<div class="hero bad"><h1>Teraz ju nechaj 12 hodín stáť.</h1><p>Tri čistenia za sebou stačia, ďalšie by len míňali atrament. Zaschnutý atrament sa cez noc často uvoľní. Zajtra vytlač vzor znova.</p><p>Ak budú čiary chýbať aj potom, zostáva hĺbkové čistenie Power Cleaning. To je len v nástroji Epson: Systémové nastavenia, Tlačiarne a skenery, L3270, Voľby a zásoby, Utilita. V každej nádržke musí byť aspoň tretina atramentu, inak sa môže tlačiareň poškodiť.</p></div>`;
  if (step === 'good') h = `<div class="hero ok"><h1>Dýzy sú v poriadku.</h1><p>Pásiky teda robí posun hlavy alebo nastavenie. Zapni režim proti pásikom: hlava tlačí len jedným smerom a vo vysokej kvalite. Je to pomalšie.</p><button class="btn main" data-s="calm">${calm() ? 'Zapnuté, vytlačiť skúšobnú stranu' : 'Zapnúť a vytlačiť skúšobnú stranu'}</button><p class="job">${note}</p></div>
    <ol class="steps"><li><div>Skontroluj, že v Tlači máš nastavený ten typ papiera, ktorý je v tlačiarni.</div></li><li><div>Pásiky sú stále tam? Zarovnaj hlavu.<small>Zarovnanie je len v nástroji Epson: Systémové nastavenia, Tlačiarne a skenery, L3270, Voľby a zásoby, Utilita, Print Head Alignment. Stačí raz.</small></div></li></ol>`;
  if (step) h += '<div><button class="btn quiet" data-s="">Začať znova</button></div>';
  $('#pasiky').innerHTML = h;
  if (left > 0 && tab === 'pasiky') setTimeout(() => { if (tab === 'pasiky' && !step) stripes(); }, 1000);
}
$('#pasiky').addEventListener('click', async e => {
  const b = e.target.closest('[data-s]'); if (!b) return; const s = b.dataset.s, el = $('#pasiky .job');
  if (s === 'nozzle' || s === 'clean') {
    if (sending || !need(el)) return;
    sending = true; b.disabled = true; el.textContent = 'Posielam…';
    try {
      await post('maint?' + q({ ip: P.ip, cmd: s }));
      if (s === 'clean') { rounds.push(Date.now()); store.set('cistenie', JSON.stringify(rounds)); wait = Date.now() + 180e3; step = ''; note = 'Čistenie beží. Keď prestane blikať kontrolka napájania, vytlač vzor znova.'; }
      else { step = 'look'; note = 'Vzor je odoslaný.'; }
      sending = false; stripes();
    } catch (x) { sending = false; b.disabled = false; el.innerHTML = `<span class="err">${esc(x.message)}</span>`; }
    return;
  }
  if (s === 'calm') {
    const f = $('#opts').elements; f.uni.checked = true; f.quality.value = '2'; $('#opts').dispatchEvent(new Event('input'));
    return printPages([testPage()], { paper: 'A4', media: 'plain', quality: '2', uni: 1, mono: '0', fit: 'actual', copies: 1 }, 'Skúšobná strana', el, b);
  }
  step = s; note = ''; stripes();
});

/* ---------- štart ---------- */
try { for (const [k, v] of Object.entries(JSON.parse(store.get('tlac') || '{}'))) { const f = $('#opts').elements[k]; if (f && k !== 'uni') f.value = v; else if (f) f.checked = v === '1'; } } catch {}
go('spojenie'); draw(); paint();
async function hello() {
  info = await api('hello').catch(() => ({})); $('#quit').hidden = !info.local;
  const u = info.phone?.[0];
  if (u && info.local) { const c = qrcode(0, 'M'); c.addData(u); c.make(); $('#qr').innerHTML = c.createSvgTag({ scalable: true, margin: 0 }); $('#purl').textContent = $('#purl').href = u; const ip = info.phone[1]; if (ip && u.includes('.local')) $('#purl2').textContent = 'Ak sa na telefóne neotvorí, skús ' + ip;
    $('#copyUrl').onclick = async e => { try { await navigator.clipboard.writeText(u); e.target.textContent = 'Skopírované, pošli ho ďalej'; } catch { getSelection().selectAllChildren($('#purl')); } }; $('#phone').hidden = false; }
}
hello().then(tick);
