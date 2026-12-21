"""
Password hashing and the HTTP Basic Auth guards.

Commands with physical-world effects (waking a car, changing its charge limit)
are gated behind ``require_auth``.  The guard **fails closed**: when Basic Auth
has not been configured the commands are refused outright rather than left open,
so an unprotected deployment cannot be driven by anyone who can reach the port.

Changing the credentials themselves, or a vehicle's configuration, could be used
to get around that, so those endpoints use ``require_auth_if_configured``: open
for first-time setup, guarded as soon as Basic Auth is configured.
"""

import secrets
from typing import Annotated

import bcrypt
from fastapi import Depends, HTTPException
from fastapi.security import HTTPBasic, HTTPBasicCredentials

from tesla_smart_charger import logger
from tesla_smart_charger.app_config import AppConfig

tsc_logger = logger.get_logger()

# auto_error=False so a missing header reaches us as None — we return our own
# 401 with a WWW-Authenticate challenge, and a 403 when auth isn't configured.
_basic = HTTPBasic(auto_error=False)

_UNAUTHENTICATED_HEADERS = {"WWW-Authenticate": 'Basic realm="tesla-smart-charger"'}

AUTH_DISABLED_DETAIL = (
    "Vehicle commands are disabled because HTTP Basic Auth is not enabled. "
    "Enable it under Settings → Security to use them."
)

_app_config: AppConfig | None = None


def init(app_config: AppConfig) -> None:
    """Inject the shared AppConfig instance used by the auth guard."""
    global _app_config
    _app_config = app_config


def hash_password(password: str) -> str:
    """Hash a password with bcrypt (a required dependency — see pyproject.toml)."""
    return bcrypt.hashpw(password.encode(), bcrypt.gensalt()).decode()


def check_password(password: str, hashed: str) -> bool:
    """
    Verify a password against a stored hash produced by `hash_password`.

    bcrypt raises for input it cannot handle, such as over 72 bytes; that is
    simply not a match.
    """
    try:
        return bcrypt.checkpw(password.encode(), hashed.encode())
    except ValueError:
        return False


def auth_configured() -> bool:
    """Whether Basic Auth is enabled *and* has a usable username + password hash."""
    if _app_config is None:
        return False
    auth = _app_config.system.auth
    return bool(auth.enabled and auth.username and auth.passwordHash)


def require_auth(
    credentials: Annotated[HTTPBasicCredentials | None, Depends(_basic)],
) -> str:
    """
    FastAPI dependency guarding the vehicle command endpoints.

    Raises 503 before the app is wired, 403 when Basic Auth has not been
    configured (fail closed — see the module docstring), and 401 when
    credentials are absent or wrong.  Returns the authenticated username.
    """
    if _app_config is None:
        raise HTTPException(status_code=503, detail="Not initialised")

    if not auth_configured():
        raise HTTPException(status_code=403, detail=AUTH_DISABLED_DETAIL)

    if credentials is None:
        raise HTTPException(
            status_code=401,
            detail="Authentication required.",
            headers=_UNAUTHENTICATED_HEADERS,
        )

    auth = _app_config.system.auth
    # compare_digest on the username too: a plain == leaks its length/prefix
    # through timing, and the password check below is only reached on a match.
    username_ok = secrets.compare_digest(
        credentials.username.encode(), auth.username.encode()
    )
    password_ok = check_password(credentials.password, auth.passwordHash)
    if not (username_ok and password_ok):
        tsc_logger.warning(
            "Rejected command request for user %r: invalid credentials.",
            credentials.username,
        )
        raise HTTPException(
            status_code=401,
            detail="Invalid credentials.",
            headers=_UNAUTHENTICATED_HEADERS,
        )

    return credentials.username


def require_auth_if_configured(
    credentials: Annotated[HTTPBasicCredentials | None, Depends(_basic)],
) -> None:
    """
    FastAPI dependency for endpoints that must work before auth is set up.

    Leaves them open until Basic Auth is configured, then behaves like
    ``require_auth``.
    """
    if auth_configured():
        require_auth(credentials)


def validate_credentials(username: str, password: str) -> None:
    """
    Reject credentials that could never be used to sign in again.

    FastAPI decodes Basic Auth headers as ASCII and splits them at the first
    colon, and bcrypt accepts at most 72 bytes.
    """
    if not (username.isascii() and password.isascii()):
        msg = "Username and password may only contain ASCII characters."
        raise ValueError(msg)
    if ":" in username:
        msg = "Username must not contain a colon."
        raise ValueError(msg)
    if len(password) > 72:
        msg = "Password must be at most 72 characters."
        raise ValueError(msg)
