// /mockup에서만 app.js보다 먼저 돈다. 서버 대신 지어낸 배송을 차례로 보내 움직임을 보여 준다. 아무것도 저장하지 않는다.
(() => {
  const at = hours => new Date(Date.now() + hours * 36e5).toISOString();
  const today = days => new Date(Date.now() + days * 864e5).toLocaleDateString('sv'); // 2006-01-02
  // 제목(subject)이 있는 배송이 새로 나타나면 앱은 메일을 읽는 연출을 한다. "새 메일"에만 넣는다
  const parcel = (stage, more, place = '') => ({
    order: '', depot: false, subject: '', due: '', slot: '', guess: false, alert: '', note: '', checked: at(0), stage,
    steps: [0, 1, 2, 3, 4].map(i => i <= stage ? { at: at((i - stage) * 6 - .1), place: i ? place : `${more.shop} 메일` } : null), ...more,
  });
  const rocket = s => parcel(s, { number: '1000000000001', order: '1000000000001', carrier: '', courier: '쿠팡 로켓배송', item: '보리차 1.5L, 12개', shop: '쿠팡', by: at(6), due: today(s < 3 ? 1 : 0), slot: '20시 전' }, '송파1');
  const ship = s => parcel(s, { number: '990000000001', order: '1120000000000001', carrier: 'cn.cainiao.global', courier: '알리 국제배송', item: '무선 조명 스탠드 외 1개', items: ['무선 조명 스탠드', '접이식 책상'], with: ['1120000000000002'], shop: 'AliExpress', ride: 'ship', eta: today(5), due: s < 3 ? today(5) : '' });
  const plane = (s, more) => parcel(s, { number: 'HW000000001GB', carrier: 'overseas', courier: 'Royal Mail', item: '장난감 자동차 외 2개', shop: 'Toy Shop', ...more }, 'Midlands');
  const korea = s => parcel(s, { number: '6000000000000', order: 'HW000000001GB', depot: true, carrier: 'kr.epost', courier: '우체국택배', item: '장난감 자동차 외 2개', shop: 'Toy Shop', due: s < 3 ? today(1) : '' }, '동서울우편집중국');
  const truck = s => parcel(s, { number: '500000000001', carrier: 'kr.cjlogistics', courier: 'CJ대한통운', item: '세라믹 드리퍼 02', shop: '29CM', due: s < 3 ? today(1) : '', slot: s === 3 ? '14~16시' : '' }, '옥천HUB');
  const mail = parcel(0, { number: '400000000005', carrier: 'kr.hanjin', courier: '한진택배', item: '린넨 커튼 아이보리 2장', shop: '오늘의집', subject: '주문하신 상품이 발송되었습니다' });

  const STEPS = ['준비', '집화', '이동 중', '배달 중', '도착'], trip = make => STEPS.map((name, s) => [name, [make(s)]]);
  const rest = [truck(3), rocket(2), ship(2), plane(2)];
  const SCENES = {
    로켓배송: trip(rocket),
    알리: trip(ship),
    배대지: [...trip(plane).slice(0, 3), ['배대지 도착', [plane(0, { depot: true, order: 'HW000000001GB', carrier: '' })]], ...trip(korea).slice(1).map(([name, list]) => [`한국 ${name}`, list])],
    국내: trip(truck),
    '새 메일': [['메일이 오기 전', rest], ['메일에서 등록', [...rest, mail]]],
  };
  const names = Object.keys(SCENES);

  let source, name = names[0], step = 0, timer;
  window.EventSource = class { constructor() { source = this; setTimeout(show); } close() {} };
  window.fetch = async () => new Response('목업에서는 저장하지 않아요.', { status: 422 });
  Object.defineProperty(window, 'localStorage', { value: { getItem: () => null, setItem() {} } });

  const bar = document.createElement('div');
  bar.className = 'mockup';
  bar.innerHTML = `<div>${names.map(n => `<button data-scene="${n}">${n}</button>`).join('')}</div>
    <div><button data-move="-1" aria-label="이전 단계">◀</button><span></span><button data-play></button><button data-move="1" aria-label="다음 단계">▶</button></div>`;
  const style = document.createElement('style');
  style.textContent = `html { scroll-padding-bottom: 132px; } body { padding-bottom: 132px; } #notices { display: none; }
    .mockup { position: fixed; z-index: 9; inset: auto 0 0; max-width: 480px; margin: auto; padding: 12px 16px calc(12px + env(safe-area-inset-bottom)); display: grid; gap: 8px; background: var(--paper); border-top: 1px solid var(--line); }
    .mockup div { display: flex; gap: 6px; align-items: center; }
    .mockup button { min-height: 44px; padding: 0 12px; border-radius: 12px; background: var(--raise); font-size: 14px; font-weight: 500; text-align: center; white-space: nowrap; }
    .mockup [data-scene] { flex: 1; padding: 0; } .mockup [aria-pressed=true] { background: var(--ink); color: var(--paper); }
    .mockup span { flex: 1; font-size: 14px; }`;
  document.body.append(style, bar);

  function show() {
    const [label, deliveries] = SCENES[name][step];
    source?.onmessage({ data: JSON.stringify({ deliveries, mail: [{ name: 'Gmail', checked: at(0), error: '' }], couriers: [], pushKey: '', browser: '', stuck: [] }) });
    bar.querySelector('span').textContent = `${step + 1}/${SCENES[name].length} ${label}`;
    bar.querySelector('[data-play]').textContent = timer ? '멈춤' : '재생';
    for (const b of bar.querySelectorAll('[data-scene]')) b.ariaPressed = b.dataset.scene === name;
  }
  // 한 배송이 끝나면 다음 배송으로 넘어간다
  function move(by) {
    step += by;
    if (step < 0 || step >= SCENES[name].length) {
      name = names.at((names.indexOf(name) + by) % names.length);
      step = by > 0 ? 0 : SCENES[name].length - 1;
    }
    show();
  }
  const play = on => { clearInterval(timer); timer = on ? setInterval(move, 3400, 1) : 0; };
  bar.onclick = e => {
    const { scene, move: by, play: toggle } = e.target.dataset;
    if (toggle !== undefined) { play(!timer); return show(); }
    if (scene) { name = scene; step = 0; play(true); return show(); }
    if (by) { play(false); move(+by); }
  };
  play(true);
})();
