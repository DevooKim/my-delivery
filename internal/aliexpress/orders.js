// 로그인한 브라우저의 알리 배송 조회 화면 안에서 돈다. 아직 열리는 중이면 null을 준다.
// 화면이 쓰는 조회 함수를 그대로 불러, 화면을 한 번만 열고 여러 주문을 묻는다.
(async ids => {
  if (document.readyState !== 'complete' || location.href === 'about:blank') return null;
  if (/login/.test(location.host + location.pathname)) return { stuck: true };
  if (!window.lib?.mtop) return null;
  const orders = {};
  try {
    for (const id of ids) {
      const { data } = await lib.mtop.request({
        api: 'mtop.ae.ld.querydetail.ultron', v: '1.0', type: 'GET', dataType: 'json', timeout: 15000,
        data: { terminalType: 'PC_ULTRON', timeZone: 'GMT+09:00', _lang: 'ko_KR', _currency: 'KRW', tradeOrderId: id },
      });
      const fields = type => Object.values(data.module.data).find(x => x?.type === type)?.fields;
      orders[id] = {
        waybill: fields('ae_ahe_shipping_ship_info')?.mailNo ?? '',
        eta: +(fields('shipping_tracking_top_resource')?.endEtaTime ?? 0),
        events: JSON.stringify(fields('shipping_tracking_tracking_list')?.trackingInfos ?? []),
      };
    }
  } catch (e) {
    const why = String(e?.ret ?? e);
    return /SESSION|LOGIN|VALIDATE|RGV587/.test(why) ? { stuck: true } : { error: why };
  }
  return { orders };
})
