const $ = id => document.getElementById(id);
const app = $('app'), sheet = $('sheet');
const EASE = 'cubic-bezier(.22,1,.36,1)';
const calm = matchMedia('(prefers-reduced-motion: reduce)');
const sleep = ms => new Promise(r => setTimeout(r, ms));

const STEP = ['준비', '집화', '이동', '배달', '도착'];
const STEP_FULL = ['송장 확인', '집화', '이동 중', '배달 출발', '배달 완료'];
const SKY = ['#b4d9ea', '#34456a', '#0c1424', '#94c9e8', '#e9e5dc']; // 상태 표시줄을 하늘과 잇는 색

// 화면에 보이는 배송. 마지막으로 본 것을 남겨 두었다가 다시 열 때 거기서 이어서, 그사이 바뀐 것이 움직임으로 보인다.
let deliveries = JSON.parse(localStorage.getItem('deliveries'));
let server = null, offline = false; // 서버가 마지막으로 보낸 전부
let openId = null, heroId = null, noticeHTML = '';
const find = id => deliveries?.find(d => d.number === id);
const focus = () => find(openId ?? heroId);
// 보고 있던 배송이 맨 위에 그대로 있어도 되는지. 방금 도착한 배송은 홈을 다시 열 때까지 자리를 지킨다
const settled = () => focus() && (openId || focus().stage === 4 || upcoming()[0].number === heroId);

/* ---------- 날짜와 순서 ---------- */
const midnight = t => new Date(t).setHours(0, 0, 0, 0);
const daysFrom = t => Math.round((midnight(t) - midnight(Date.now())) / 864e5); // 어제 -1, 오늘 0, 내일 1
const DAY = { '-2': '그제', '-1': '어제', 0: '오늘', 1: '내일', 2: '모레' };
const day = t => DAY[daysFrom(t)] ?? `${new Date(t).getMonth() + 1}월 ${new Date(t).getDate()}일`;
const clock = t => new Date(t).toLocaleTimeString('ko-KR', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
const ago = t => { const m = Math.floor((Date.now() - new Date(t)) / 6e4); return m < 1 ? '방금' : m < 60 ? `${m}분 전` : `${Math.floor(m / 60)}시간 전`; };

// 며칠 뒤 도착하는지. 예정일이 지났으면 음수, 아직 모르면 9
const daysLeft = d => d.due ? daysFrom(`${d.due}T00:00`) : d.stage === 3 ? daysFrom(d.steps[3].at) : 9;
const arrival = d => d.due ? day(`${d.due}T00:00`) : ''; // 해외 배송은 어림할 수 없다
// 먼저 도착하는 순서. 첫 번째가 홈 맨 위에 온다
const upcoming = () => deliveries.filter(d => d.stage < 4)
  .sort((a, b) => Math.max(0, daysLeft(a)) - Math.max(0, daysLeft(b)) || b.stage - a.stage || parseInt(a.slot || 99) - parseInt(b.slot || 99));
const received = () => deliveries.filter(d => d.stage === 4).sort((a, b) => new Date(b.steps[4].at) - new Date(a.steps[4].at));

/* ---------- 문구 ---------- */
// 상품명과 제목은 메일에서 온 글자라 태그로 읽히지 않게 바꾼다
const esc = s => s.replace(/[&<>"']/g, c => `&#${c.charCodeAt()};`);
const short = s => s.length > 26 ? `${s.slice(0, 25)}…` : s;
const dots = (...parts) => short(parts.filter(Boolean).join(' · '));
const spaced = n => /\D/.test(n) ? n : n.length === 13 ? n.replace(/(.{5})(.{4})/, '$1 $2 ') : n.replace(/.{4}(?=.)/g, '$& ');

const DOOR = /문\s?앞|경비실|관리실|택배함|소화전/; // 서버(internal/track)와 같은 목록
// 주문만 알고 송장번호를 모르는 배송. 쿠팡은 도착 약속(by)이 있어 따로 본다
const waiting = d => !d.carrier && !d.by;
// 이동 장면의 탈것. 알리 화면에 배로 온다고 적혀 있지 않으면 해외 배송은 비행기다
const ride = d => d.courier.includes('로켓') ? 'rocket' : ['cn.cainiao.global', 'overseas'].includes(d.carrier) ? d.ride || 'plane' : 'truck';
// 쿠팡이 직접 배달하면 carrier가 없다. 주문 화면을 못 봤을 때(guess)는 주문 메일에 적힌 도착 약속만 안다
function headline(d) {
  const { at, place } = d.steps[d.stage] ?? {}, left = daysLeft(d);
  const promise = [arrival(d), d.slot, '도착'].filter(Boolean).join(' ');
  if (waiting(d)) return d.depot ? ['배대지에 도착했어요', '한국 송장번호를 넣어 주세요'] : ['송장 대기 중', dots(d.shop, '송장번호를 넣어 주세요')];
  if (d.guess) return [d.stage === 4 ? '도착했을 시간이에요' : promise, dots(d.courier, '주문 메일 기준')];
  if (d.alert) return [d.alert, dots(d.note || d.courier)];
  if (d.stage === 0 && d.carrier) return ['출발 준비 중', dots('송장 확인', d.courier)];
  if (d.stage === 4) return [DOOR.test(place) ? `${place}에 도착` : '도착했어요', dots('배달 완료', clock(at))];
  const sub = Date.now() - new Date(d.checked) > 3 * 36e5 ? dots('조회가 안 되고 있어요', d.courier) : dots(['상품 준비 중', '집화 완료', '이동 중', '배달 중'][d.stage], d.stage && place || d.courier);
  if (left < 0) return ['늦어지고 있어요', sub];
  if (!d.carrier) return [promise, sub];
  if (d.stage === 3) return [d.slot ? `오늘 ${d.slot} 도착` : '오늘 도착', sub];
  return [d.due ? `${arrival(d)}${d.eta ? '까지' : ''} 도착 예정` : '오는 중이에요', sub];
}
const eta = d => waiting(d) ? '송장 대기' : d.alert ? '확인 필요' : d.stage === 0 && d.carrier ? '출발 전' : d.stage === 4 ? day(d.steps[4].at) : daysLeft(d) < 0 ? '지연' : d.stage === 3 ? d.slot || '오늘' : arrival(d) || '오는 중';
const when = (d, i) => {
  if (d.steps[i]) return `${day(d.steps[i].at)} ${clock(d.steps[i].at)}`;
  if (i < 4 || d.stage < 1 && d.carrier || d.alert || daysLeft(d) < 0) return '';
  return d.due && d.slot ? `${arrival(d)} ${d.slot}` : d.stage === 3 ? `오늘 ${d.slot || '중'}` : arrival(d) && `${arrival(d)} 예정`;
};

/* ---------- 움직임 ---------- */
function roll(el, text) {
  if (el.dataset.text === text) return;
  const old = [...el.children], first = !old.length;
  el.dataset.text = text;
  const line = document.createElement('span');
  el.append(line);
  if (first || calm.matches) { old.forEach(o => o.remove()); line.textContent = text; return; }
  old.forEach(o => o.animate({ opacity: 0, transform: 'translateY(-40%)' }, { duration: 180, easing: 'ease-in', fill: 'forwards' }).finished.then(() => o.remove()));
  line.append(...[...text].map(ch => Object.assign(document.createElement('span'), { textContent: ch })));
  const last = [...line.children].map((s, i) => s.animate({ opacity: [0, 1], transform: ['translateY(55%)', 'none'] }, { duration: 420, delay: 140 + i * 26, easing: EASE, fill: 'backwards' })).at(-1);
  // 글자 단위로 쪼갠 채 두면 스크린리더가 한 글자씩 읽는다
  last?.finished.then(() => line.textContent = text);
}

// 같은 data-flip 키를 가진 요소를 바뀌기 전 자리에서 새 자리로 옮긴다. 줄(row:)은 이동만, 나머지는 등장도 한다.
function morph(change, duration = 520) {
  const seen = new Map([...app.querySelectorAll('[data-flip]')].map(e => [e.dataset.flip, [e.getBoundingClientRect(), getComputedStyle(e).color]]));
  change();
  if (calm.matches) return;
  const moved = new Set();
  let entering = 0;
  for (const el of app.querySelectorAll('[data-flip]')) {
    const outer = el.parentElement.closest('[data-flip]');
    if (moved.has(outer)) { moved.add(el); continue; }
    const to = el.getBoundingClientRect(), [from, color] = seen.get(el.dataset.flip) ?? [];
    const isRow = el.dataset.flip.startsWith('row:');
    if (from) {
      const x = from.left - to.left, y = from.top - to.top;
      if (!x && !y) continue;
      moved.add(el);
      el.animate(isRow ? { transform: [`translate(${x}px,${y}px)`, 'none'] } : { transform: [`translate(${x}px,${y}px) scale(${from.height / to.height})`, 'none'], color: [color, getComputedStyle(el).color] }, { duration, easing: EASE });
    } else if (!isRow) {
      el.animate({ opacity: [0, 1], transform: ['translateY(10px)', 'none'] }, { duration: 420, delay: Math.min(entering++, 6) * 40, easing: EASE, fill: 'backwards' });
    }
  }
}

/* ---------- 화면 ---------- */
const TILE = [
  '<path fill="#8b673f" d="M13 21h22v4H13z"/><path fill="#f5efe3" d="M16 22c0-7 6-8 8-2 2-6 8-5 8 2z"/><path fill="#c8995f" d="M12 23h24v17H12z"/><path stroke="#dfb680" stroke-width="2" d="m12 23-6-7m30 7 6-7"/><use href="#label" x="25" y="31" width="8" height="6"/>',
  '<circle cx="36" cy="27" r="8" fill="#ffd58f"/><use href="#box" x="10" y="20" width="26" height="20"/><use href="#label" x="25" y="30" width="8" height="6"/>',
  '<circle cx="37" cy="11" r="4" fill="#f3ebd0"/><use href="#rig" x="-16" y="15" width="58" height="27"/><use href="#wheel" x="29" y="36" width="7" height="7"/><use href="#wheel" x="-1" y="36" width="7" height="7"/>',
  '<path fill="#dfeaea" d="M4 14h12v26H4zM32 10h12v30H32z"/><use href="#van" x="3" y="17" width="43" height="25"/><use href="#wheel" x="9" y="36" width="7" height="7"/><use href="#wheel" x="34" y="36" width="7" height="7"/>',
  '<path fill="#4b6863" d="M22 8h18v32H22z"/><path fill="#c9d0d0" d="M25 24h6v2h-6z"/><use href="#box" x="8" y="24" width="22" height="17"/><use href="#label" x="20" y="32" width="7" height="5"/>',
];
const ROCKET = '<g transform="rotate(-14 24 24)"><path fill="#ffb648" d="M9 20l-9 5 9 5z"/><use href="#rocket" x="7" y="14" width="38" height="22"/><use href="#box" x="16.500" y="23" width="7.400" height="5.800"/></g>';
const RIDE_TILE = {
  ship: { 2: '<circle cx="37" cy="10" r="4" fill="#f3ebd0"/><use href="#ship" x="1" y="16" width="46" height="20.300"/><use href="#box" x="21.500" y="23" width="7" height="5.500"/><path fill="#26396a" d="M0 35q4-3 8 0t8 0 8 0 8 0 8 0 8 0v13H0z"/>' },
  plane: { 2: '<circle cx="37" cy="10" r="4" fill="#f3ebd0"/><g transform="rotate(-6 24 24)"><use href="#plane" x="1" y="14" width="46" height="20.300"/><use href="#box" x="20.500" y="20.500" width="6.600" height="5.200"/></g><path fill="#475b87" d="M0 43a6 6 0 0 1 11-1 8 8 0 0 1 14 0 7 7 0 0 1 12 0 7 7 0 0 1 11 1v5H0z"/>' },
  rocket: { 2: `<circle cx="38" cy="9" r="4" fill="#f3ebd0"/>${ROCKET}`, 3: `<path fill="#dfeaea" d="M3 16h10v26H3zM34 22h11v20H34z"/>${ROCKET}` },
};
const tile = d => {
  const own = RIDE_TILE[ride(d)]?.[d.stage], moving = d.stage === 2 || d.stage === 3;
  return `<svg viewBox="0 0 48 48" aria-hidden="true"><path class="ground" d="M0 39h48v9H0z"/>${moving ? '<path class="dash" d="M0 45h48"/>' : ''}${own ?? TILE[d.stage]}</svg>`;
};

// 단계가 바뀌면 그림과 글의 키도 바뀌어서 morph가 새로 들어온 것으로 움직인다
const row = d => {
  const id = d.number, text = d.stage === 4 ? d.shop : d.alert || headline(d)[1];
  const meta = d.stage === 0 && !d.depot
    ? `<span data-flip="courier:${id}">${esc(d.courier)}</span><span data-flip="no:${id}">${d.carrier ? spaced(id) : d.slot}</span>`
    : `<span data-flip="meta:${id}:${d.stage}">${esc(text)}</span>`;
  return `<li data-flip="row:${id}"><button class="row${d.stage === 4 ? ' got' : ''}" data-id="${id}">
    <span class="tile" data-stage="${d.stage}" data-flip="tile:${id}:${d.stage}">${tile(d)}</span>
    <span><b data-flip="title:${id}">${esc(d.item)}</b><span class="meta">${meta}</span></span>
    <span class="eta" data-flip="eta:${id}:${d.stage}">${eta(d)}</span></button></li>`;
};
const lists = () => {
  const list = (title, key, ds) => `<section><h2 data-flip="row:${key}">${title}</h2><ul id="${key}">${ds.filter(d => d.number !== heroId).map(row).join('')}</ul></section>`;
  return list('다음 배송', 'coming', upcoming()) + list('받은 배송', 'got', received());
};
const home = () => `${heroId ? `<div class="tape" data-flip="tape"><div class="track"><i></i></div><div class="carry"><svg class="spool"><use href="#spool"/></svg></div>
    <ol>${STEP.map(s => `<li>${s}</li>`).join('')}</ol></div>` : ''}
  <div id="notices">${noticeHTML}</div><div id="lists">${lists()}</div><div class="tools"><button data-add="">송장번호로 추가</button></div>`;
const steps = d => `<div class="steps" data-flip="steps"><div class="rail"><i></i></div><div class="carry"><svg class="spool"><use href="#spool"/></svg></div>
    <ol>${[d.depot ? '해외 배송' : d.order ? '주문 확인' : STEP_FULL[0], ...STEP_FULL.slice(1)].map(s => `<li><b>${s}</b><time><span class="r"></span></time><span class="where"><span class="r"></span></span></li>`).join('')}</ol></div>`;
// 송장번호를 확인할 수 있는 구매 페이지
const PAGE = {
  쿠팡: order => `https://link.coupang.com/re/MYORDERDETAIL?pageKey=${order}`,
  네이버페이: order => `https://orders.pay.naver.com/order/status/${order}`,
  AliExpress: order => `https://www.aliexpress.com/p/tracking/index.html?tradeOrderId=${order}`, // 주문 상세에는 송장번호가 없다
  // 주문 하나만 여는 주소를 알 수 없어 목록을 연다
  '29CM': () => 'https://www.29cm.co.kr/order/my-order/list',
  무신사: () => 'https://www.musinsa.com/order-service/my/order/list',
};
const detail = d => {
  const order = d.shop === '쿠팡' ? d.order.split('-')[0] : d.order; // 쿠팡 주문이 나뉘어 오면 둘째부터 -2가 붙는다
  return `
  ${d.guess || waiting(d) ? '' : steps(d)}
  <dl class="info" data-flip="info">
    <div><dt>상품</dt><dd>${(d.items ?? [d.item]).map(item => `<p>${esc(item)}</p>`).join('')}</dd></div>
    ${d.carrier ? `<div><dt>송장번호</dt><dd>${spaced(d.number)}<small>${esc(d.courier)}</small></dd><button class="copy" data-copy="${esc(d.number)}"><span class="r"><span>복사</span></span></button></div>`
      : (d.guess || waiting(d)) && !d.depot ? `<div><dt>송장번호</dt><dd>아직 몰라요<small>구매 페이지에서 확인해 주세요</small></dd><button class="copy" data-add="${esc(d.number)}">넣기</button></div>` : ''}
    ${d.carrier === 'overseas' || d.depot && !d.carrier ? `<div><dt>한국 송장</dt><dd>아직 몰라요<small>배대지가 보낸 뒤에 나와요</small></dd><button class="copy" data-add="${esc(d.number)}">넣기</button></div>` : ''}
    ${d.order ? `<div><dt>${d.depot ? '해외 송장' : '주문번호'}</dt><dd>${esc(order)}<small>${esc(d.carrier ? d.shop : d.courier)}${d.with ? ` · 주문 ${d.with.length + 1}건 합배송` : ''}</small></dd>${PAGE[d.shop] ? `<a class="copy" href="${esc(PAGE[d.shop](order))}" target="_blank" rel="noopener">구매 페이지</a>` : ''}</div>` : ''}
    ${d.by ? `<div id="browser"${server?.browser ? '' : ' hidden'}><dt>배송 조회</dt><dd>쿠팡 브라우저<small>로그인이 풀리면 열어 주세요</small></dd><a class="copy" href="${esc(server?.browser ?? '')}" target="_blank" rel="noopener">열기</a></div>` : ''}
    ${d.subject ? `<div><dt>가져온 메일</dt><dd>${esc(d.subject)}<small>${esc(d.shop)}</small></dd></div>` : ''}
  </dl>
  <button class="remove" data-remove="${esc(d.number)}">목록에서 지우기</button>`;
};

function paint() {
  const d = focus(), stage = d?.stage ?? 4;
  const [big, sub] = d ? headline(d) : deliveries ? ['배송이 없어요', '배송 메일이 오면 여기에 올라와요'] : ['연결이 안 돼요', '네트워크나 VPN을 확인해 주세요'];
  // 앞 단계로 가거나 탈것이 다르면 다른 배송을 보는 것이다. 차를 거꾸로 몰지 않고 하늘만 남긴 채 장면을 바꾼다
  const by = d ? ride(d) : 'truck', back = stage < app.dataset.stage || app.dataset.ride && app.dataset.ride !== by;
  if (back) app.removeAttribute('data-ready');
  app.dataset.stage = stage;
  app.dataset.ride = by;
  $('scene').style.background = SKY[stage];
  if (back && !calm.matches) $('art').animate({ opacity: [0, 1] }, { duration: 480, easing: 'ease-out' });
  app.toggleAttribute('data-empty', !d);
  document.querySelector('meta[name=theme-color]').content = SKY[stage];
  document.documentElement.style.setProperty('--top', SKY[stage]);
  $('hero').disabled = !!openId || !d;
  $('name').textContent = d?.item ?? '';
  $('name').dataset.flip = `title:${d?.number}`;
  $('courier').textContent = d?.courier ?? '';
  roll($('big'), big); roll($('sub'), sub);
  sheet.querySelectorAll('.tape li, .steps li').forEach((li, i) => {
    li.dataset.state = i < stage ? 'past' : i === stage ? 'now' : 'next';
    const [time, place] = li.querySelectorAll('.r');
    if (time) { roll(time, when(d, i)); roll(place, d.steps[i]?.place ?? ''); }
  });
  if ('ready' in app.dataset) return;
  app.offsetWidth; // 새 장면은 제자리에서 시작하고 그 뒤로만 움직인다
  app.dataset.ready = '';
}

function show(id) {
  const moved = openId !== id, focusVisible = document.activeElement.matches(':focus-visible');
  morph(() => {
    if (moved) scrollTo(0, 0);
    openId = id;
    // 도착한 배송은 그날까지만, 홈을 다시 열기 전까지만 맨 위에 남는다
    if (!id) heroId = (upcoming()[0] ?? received().find(d => !daysFrom(d.steps[4].at)))?.number;
    app.toggleAttribute('data-open', !!id);
    sheet.innerHTML = id ? detail(find(id)) : home();
    paint();
  });
  notices();
  // 누른 줄이 사라지므로 키보드 위치를 새 화면 첫 버튼으로 옮긴다
  if (moved) $(id ? 'back' : 'hero').focus({ preventScroll: true, focusVisible });
}

// 주소의 #송장번호가 열린 배송이다. 알림을 누르면 이 주소로 들어온다
const route = () => { const id = location.hash.slice(1); return find(id) ? id : null; };
onhashchange = () => deliveries && show(route());
sheet.onclick = async e => {
  const target = e.target.closest('[data-id], [data-copy], [data-push], [data-add], [data-remove]');
  if (!target) return;
  if ('add' in target.dataset) return openAdd(target.dataset.add);
  if (target.dataset.remove) return remove(target.dataset.remove);
  if (target.dataset.id) { history.pushState({ fromHome: true }, '', `#${target.dataset.id}`); return show(target.dataset.id); }
  if ('push' in target.dataset) return enablePush();
  await navigator.clipboard.writeText(target.dataset.copy);
  const label = target.querySelector('.r');
  roll(label, '복사됨');
  setTimeout(() => roll(label, '복사'), 1600);
};
$('hero').onclick = () => { history.pushState({ fromHome: true }, '', `#${heroId}`); show(heroId); };
$('back').onclick = () => {
  if (history.state?.fromHome) return history.back();
  history.replaceState(null, '', '/');
  show(null);
};

/* ---------- 서버와 맞추기 ---------- */
// 날이 바뀌면 "내일"이 "오늘"이 되므로 날짜도 함께 본다. 조회 시각만 바뀐 것은 다시 그리지 않는다
const keyOf = list => new Date().toDateString() + JSON.stringify(list, (k, v) => k === 'checked' ? undefined : v);
let shown = deliveries && keyOf(deliveries), settling = false;
const opened = deliveries && sleep(600); // 마지막으로 본 모습을 알아볼 만큼 두었다가 바꾼다

// 화면이 서버와 같아질 때까지 반영한다. 연출 중에 온 변화는 끝난 뒤에 이어서 반영한다
async function settle() {
  if (settling) return;
  settling = true;
  try {
    await opened;
    for (let next; keyOf(next = server.deliveries ?? []) !== shown;) {
      const fresh = deliveries ? next.filter(d => !find(d.number)) : [];
      if (fresh.length === 1 && fresh[0].subject && !openId && !route()) await readMail(fresh[0], next); // 직접 넣은 배송은 메일이 없다
      else apply(next);
      shown = keyOf(next);
      localStorage.setItem('deliveries', JSON.stringify(next));
    }
    deliveries = server.deliveries ?? [];
  } finally {
    settling = false;
  }
}

function apply(next) {
  const before = focus();
  deliveries = next;
  const now = focus();
  if (!before || !settled() || route() !== openId || before.guess !== now.guess || waiting(before) !== waiting(now)) return show(route());
  morph(() => {
    if (!openId) $('lists').innerHTML = lists();
    paint();
  });
  if (now.stage !== before.stage || now.alert !== before.alert) $('live').textContent = `${now.item}. ${headline(now)[0]}`;
}

// 새 메일의 글자가 그대로 목록의 한 줄이 된다
async function readMail(d, next) {
  apply(next.filter(x => x !== d));
  await sleep(120);
  roll($('watch'), '메일 읽는 중');
  morph(() => $('coming').insertAdjacentHTML('beforeend', `<li class="mail" data-flip="row:${d.number}"><div class="letter">
    <span class="from" data-flip="from"><svg class="icon"><use href="#i-mail"/></svg></span>
    <p data-flip="subject"><b>${esc(d.shop)}</b><br>${esc(d.subject)}</p>
    <dl data-flip="row:body"><dt>상품</dt><dd><mark style="--n:0" data-flip="title:${d.number}">${esc(d.item)}</mark></dd><dt>${d.carrier ? '택배사' : '배송'}</dt><dd><mark style="--n:1" data-flip="courier:${d.number}">${esc(d.courier)}</mark></dd><dt>${d.carrier ? '송장번호' : '도착'}</dt><dd><mark style="--n:2" data-flip="no:${d.number}">${d.carrier ? spaced(d.number) : headline(d)[0]}</mark></dd></dl></div></li>`));
  const mail = sheet.querySelector('.mail');
  mail.scrollIntoView({ block: 'nearest', behavior: calm.matches ? 'auto' : 'smooth' });
  await sleep(620);
  mail.classList.add('reading');
  await sleep(1500);
  deliveries = next;
  watch();
  if (openId) return; // 그사이 다른 배송을 열었다
  if (!settled()) return show(null); // 기다리던 배송보다 먼저 오면 이 배송이 맨 위로 간다
  morph(() => $('lists').innerHTML = lists(), 640);
  sheet.querySelector(`[data-id="${d.number}"]`)?.classList.add('fresh');
}

function watch() {
  const mail = server?.mail ?? [], broken = mail.find(m => m.error), waiting = mail.some(m => !m.checked);
  roll($('watch'), offline ? '연결 안 됨' : !server ? '연결 중' : !mail.length ? '연결된 메일 없음' : broken ? `${broken.name} 확인 필요` : waiting ? '메일 확인 중'
    : `${ago(mail.map(m => m.checked).sort()[0])} 메일 확인`);
}

let stream;
function connect() {
  stream?.close();
  if (document.hidden) return;
  stream = new EventSource('/api/events');
  stream.onmessage = e => {
    offline = false;
    server = JSON.parse(e.data);
    if (!settling) watch();
    if ($('browser')) { // 알림을 눌러 열면 상세 화면이 서버의 답보다 먼저 그려진다
      $('browser').hidden = !server.browser;
      $('browser').querySelector('a').href = server.browser;
    }
    notices();
    settle();
  };
  stream.onerror = () => {
    offline = true;
    watch();
    if (!deliveries) paint();
    if (stream.readyState === EventSource.CLOSED) setTimeout(connect, 5000);
  };
}

/* ---------- 알림 ---------- */
const notice = (title, body, button = '') => `<div class="notice"><p><b>${title}</b>${body}</p>${button}</div>`;
let pushProblem = '';
async function notices() {
  if (!server) return;
  const push = await pushState();
  const html = (server.mail ?? []).filter(m => m.error).map(m => notice(`${m.name} 메일을 확인할 수 없어요`, m.error)).join('')
    + (server.stuck ?? []).map(shop => notice(`${shop} 로그인을 확인해 주세요`, '로그인이 풀렸거나, 주문한 계정이 아니거나, 접속이 막혔어요.', server.browser && `<a href="${esc(server.browser)}" target="_blank" rel="noopener">열기</a>`)).join('')
    + (push === 'off' ? notice('배송 상태가 바뀌면 알려드릴게요', pushProblem, '<button data-push>알림 켜기</button>') : push === 'install' ? notice('알림을 받으려면 앱으로 추가해 주세요', '공유 버튼을 누르고 ‘홈 화면에 추가’를 고르세요.') : '');
  if (html === noticeHTML) return;
  noticeHTML = html;
  if ($('notices')) morph(() => $('notices').innerHTML = html);
}

const keyText = buf => btoa(String.fromCharCode(...new Uint8Array(buf))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
let registered = '';
async function pushState() {
  if (!('PushManager' in window && 'Notification' in window)) {
    const ios = /iPhone|iPad/.test(navigator.userAgent) || navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1;
    return ios && !matchMedia('(display-mode: standalone)').matches ? 'install' : '';
  }
  if (Notification.permission === 'denied') return '';
  const sub = await (await navigator.serviceWorker.ready).pushManager.getSubscription();
  if (!sub || Notification.permission !== 'granted') return 'off';
  // 서버 키가 바뀌었으면 예전 구독으로는 알림이 오지 않는다
  if (keyText(sub.options.applicationServerKey) !== server.pushKey) { await sub.unsubscribe(); return 'off'; }
  if (registered !== sub.endpoint && await register(sub)) registered = sub.endpoint;
  return '';
}
const register = async sub => (await fetch('/api/push', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(sub) }).catch(() => ({}))).ok;
async function enablePush() {
  pushProblem = '';
  try {
    if (await Notification.requestPermission() === 'granted') {
      await (await navigator.serviceWorker.ready).pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: server.pushKey });
    }
  } catch {
    pushProblem = '켜지 못했어요. 잠시 뒤 다시 눌러 주세요.';
  }
  notices();
}

/* ---------- 직접 넣기 ---------- */
let adding = null; // 송장번호를 채울 주문. 없으면 새 배송이다
function openAdd(id) {
  adding = find(id) ?? null;
  $('add-form').reset();
  $('add-title').textContent = adding ? '송장번호 넣기' : '배송 추가';
  $('add-item-label').hidden = !!adding;
  $('add-problem').textContent = '';
  $('add-carrier').replaceChildren(new Option('자동으로 찾기', ''), ...(server?.couriers ?? []).map(c => new Option(c.name, c.id)));
  if (adding?.shop === 'AliExpress') $('add-carrier').value = 'cn.cainiao.global'; // 번호만으로는 알리인지 알 수 없다
  $('add').showModal();
}
$('add-cancel').onclick = () => $('add').close();
$('add').onclick = e => { if (e.target === $('add')) $('add').close(); }; // 바깥을 누르면 닫는다
$('add-form').onsubmit = async e => {
  e.preventDefault();
  const save = $('add-save');
  save.disabled = true;
  save.textContent = '찾는 중…';
  $('add-problem').textContent = '';
  try {
    const res = await fetch('/api/deliveries', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ text: $('add-text').value, carrier: $('add-carrier').value, item: $('add-item').value, order: adding?.number ?? '' }) });
    if (res.ok) {
      const { number } = await res.json();
      $('add').close();
      if (adding) { // 주문번호로 열어 둔 화면을 송장번호로 이어서 보여 준다
        history.replaceState(history.state, '', `#${number}`);
        if (find(number)) show(route());
      }
    } else {
      $('add-problem').textContent = await res.text();
    }
  } catch {
    $('add-problem').textContent = '연결이 안 돼요. 잠시 뒤 다시 해 주세요.';
  }
  save.disabled = false;
  save.textContent = '추가';
};
async function remove(id) {
  if (!confirm('목록에서 지울까요?')) return;
  const res = await fetch(`/api/deliveries/${encodeURIComponent(id)}`, { method: 'DELETE' }).catch(() => null);
  if (res?.ok) $('back').click();
}

/* ---------- 시작 ---------- */
navigator.serviceWorker?.register('/sw.js');
if (deliveries) show(route());
watch();
connect();
document.onvisibilitychange = connect;
setInterval(() => { if (!settling) watch(); if (deliveries) paint(); }, 30e3);
