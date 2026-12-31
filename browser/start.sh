set -e
export DISPLAY=:0 PYTHONPATH=/opt LANG=ko_KR.UTF-8 LANGUAGE=ko # 쇼핑몰 화면을 한국어로 받는다. LANG이 비면 LANGUAGE도 무시된다
Xvfb :0 -screen 0 1280x860x24 -nolisten tcp &
until [ -S /tmp/.X11-unix/X0 ]; do sleep 0.2; done
x11vnc -localhost -rfbport 5900 -forever -shared -nopw -quiet 2>/dev/null &
websockify --web /usr/share/novnc --auth-plugin owner.Owner --auth-source "${ORIGIN:?원격 화면을 여는 주소}" 8080 127.0.0.1:5900 &
# Chrome은 디버깅 포트를 컨테이너 안에만 연다. 이 포트에 닿으면 로그인한 계정을 그대로 쓸 수 있으니 앱에만 잇는다
socat TCP-LISTEN:9223,fork,reuseaddr TCP:127.0.0.1:9222 &
rm -f /profile/Singleton* # 컨테이너가 바뀌면 호스트 이름이 달라져 Chrome이 다른 컴퓨터가 쓰는 프로필로 안다
exec google-chrome --user-data-dir=/profile --no-first-run --no-default-browser-check --hide-crash-restore-bubble \
  --no-sandbox --disable-dev-shm-usage --log-level=3 --window-position=0,0 --window-size=1280,860 \
  --remote-debugging-port=9222 --remote-allow-origins=http://localhost https://www.coupang.com/ https://www.aliexpress.com/p/order/index.html
