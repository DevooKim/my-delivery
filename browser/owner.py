import os

from websockify.auth_plugins import AuthenticationError, ExpectOrigin


class Owner(ExpectOrigin):
    """원격 화면에 다른 사이트나 허용하지 않은 기기가 붙지 못하게 한다."""

    def authenticate(self, headers, target_host, target_port):
        super().authenticate(headers, target_host, target_port)
        # Tailscale Serve가 보낸 기기의 주소로 덮어쓰는 헤더다. 로그인 신원으로는 막지 못한다:
        # 내 계정으로 등록한 서버도 신원이 같아서, 그 서버의 다른 앱까지 이 화면에 들어온다
        allowed = os.environ.get("ALLOW_FROM", "").split()
        if allowed and headers.get("X-Forwarded-For") not in allowed:
            raise AuthenticationError(log_msg="허용하지 않은 기기", response_code=403)
