// 로그인한 브라우저의 쿠팡 주문 화면 안에서 돈다. 아직 열리는 중이면 null을 준다.
(async id => {
  if (document.readyState !== 'complete' || location.href === 'about:blank') return null; // 새 탭은 빈 화면으로 시작한다
  if (location.host.startsWith('login.') || document.title === 'Access Denied') return { stuck: true };
  const data = doc => JSON.parse(doc.getElementById('__NEXT_DATA__')?.textContent ?? 'null')?.props.pageProps.domains;
  const groups = data(document)?.order?.entity.entities[id]?.deliveryGroupList;
  if (!groups) return { error: `${location.host} ${document.title}` };
  const events = async g => {
    const q = new URLSearchParams({ orderId: id, shipmentBoxId: g.shipmentBoxId, invoiceNumber: g.invoiceNumber, vendorItemIds: g.vendorItemIdsString });
    const html = await (await fetch('/ssr/desktop/shiptrack?' + q)).text();
    return data(new DOMParser().parseFromString(html, 'text/html'))?.shiptrackOrder?.base.goods.repBundle.box.tracking?.detailList ?? [];
  };
  // shipmentBoxId가 같으면 송장이 여럿이어도 함께 온다
  return { boxes: await Promise.all([...Map.groupBy(groups, g => g.shipmentBoxId).values()].map(async ([g]) => ({
    invoice: g.invoiceNumber ?? '', courier: g.deliveryCompany?.companyName ?? '', message: g.pddMessage?.message ?? '',
    promise: g.promisedDeliveryDate ?? 0, delivered: g.deliveredDate ?? 0, events: g.invoiceNumber ? await events(g) : [],
  }))) };
})
