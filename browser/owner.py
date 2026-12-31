import os

from websockify.auth_plugins import AuthenticationError, ExpectOrigin


class Owner(ExpectOrigin):
    """원격 화면에 다른 사이트나 남이 붙지 못하게 한다."""

    def authenticate(self, headers, target_host, target_port):
        super().authenticate(headers, target_host, target_port)
        # Tailscale Serve는 사람의 기기에서 온 요청에만 신원을 붙인다. 태그가 붙은 서버에는 없다
        need = os.environ.get("REQUIRE_HEADER")
        if need and not headers.get(need):
            raise AuthenticationError(log_msg=f"{need} 없음", response_code=403)
