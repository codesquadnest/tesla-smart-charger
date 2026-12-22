"""
Password hashing and the HTTP Basic Auth guards.

Commands with physical-world effects (waking a car, changing its charge limit)
are gated behind ``require_auth``.  The guard **fails closed**: when Basic Auth
has not been configured the commands are refused outright rather than left open,
so an unprotected deployment cannot be driven by anyone who can reach the port.

Changing the credentials themselves, or a vehicle's configuration, could be used
to get around that, so those endpoints use ``require_auth_if_configured``: open
for first-time setup, guarded as soon as Basic Auth is configured.

``GET /overload`` has its own optional token, checked by ``require_overload_token``.
"""

import hashlib
import re
import secrets
from typing import Annotated

import bcrypt
from fastapi import Depends, HTTPException, Query
from fastapi.security import (
    HTTPAuthorizationCredentials,
    HTTPBasic,
    HTTPBasicCredentials,
    HTTPBearer,
)

from tesla_smart_charger import logger
from tesla_smart_charger.app_config import AppConfig

tsc_logger = logger.get_logger()

# auto_error=False so a missing header reaches us as None — we return our own
# 401 with a WWW-Authenticate challenge, and a 403 when auth isn't configured.
basic = HTTPBasic(auto_error=False)
_bearer = HTTPBearer(auto_error=False)

_TOKEN_HASH = re.compile(r"[0-9a-f]{64}")

_UNAUTHENTICATED_HEADERS = {"WWW-Authenticate": 'Basic realm="tesla-smart-charger"'}

AUTH_DISABLED_DETAIL = (
    "Vehicle commands are disabled because HTTP Basic Auth is not enabled. "
    "Enable it under Settings → Security to use them."
)

CURRENT_TOKEN_DETAIL = (
    "An overload token is already in use and Basic Auth is off, so this change "
    "needs the current overload token."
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
    credentials: Annotated[HTTPBasicCredentials | None, Depends(basic)],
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
    credentials: Annotated[HTTPBasicCredentials | None, Depends(basic)],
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


def hash_token(token: str) -> str:
    """
    Hash an overload token for storage.

    A plain SHA-256 is enough because tokens are random, not chosen by people.
    """
    return hashlib.sha256(token.encode(errors="surrogatepass")).hexdigest()


def overload_token_set() -> bool:
    """Whether a usable overload token hash is stored."""
    if _app_config is None:
        return False
    return bool(_TOKEN_HASH.fullmatch(_app_config.system.overloadAuth.tokenHash))


def check_overload_token(token: str | None) -> bool:
    """Verify a token against the stored hash; False when none is usable."""
    if not token or not overload_token_set():
        return False
    return secrets.compare_digest(
        hash_token(token), _app_config.system.overloadAuth.tokenHash
    )


def overload_token_active(token: str) -> bool:
    """Whether the overload token is enabled and *token* is the current one."""
    return (
        _app_config is not None
        and _app_config.system.overloadAuth.enabled
        and check_overload_token(token)
    )


def require_overload_token(
    bearer: Annotated[HTTPAuthorizationCredentials | None, Depends(_bearer)],
    token: Annotated[
        str | None, Query(description="For callers that cannot send headers.")
    ] = None,
) -> None:
    """
    FastAPI dependency guarding ``GET /overload`` when its token is enabled.

    Accepts the token as a Bearer header or as ``?token=``.  Enabled without a
    usable stored token refuses every call.
    """
    if _app_config is None:
        raise HTTPException(status_code=503, detail="Not initialised")
    if not _app_config.system.overloadAuth.enabled:
        return
    if check_overload_token(bearer and bearer.credentials) or check_overload_token(
        token
    ):
        return
    tsc_logger.warning("Rejected /overload call: missing or invalid token.")
    raise HTTPException(
        status_code=401,
        detail="A valid overload token is required.",
        headers={"WWW-Authenticate": 'Bearer realm="tesla-smart-charger"'},
    )


def authorise_security_change(
    credentials: HTTPBasicCredentials | None, current_token: str | None
) -> None:
    """
    Check that the caller may change the credentials or the overload token.

    Basic Auth decides when it is configured.  Otherwise an enabled overload
    token is the only protection in place, so the caller must know it.  That
    failure is a 403 because the dashboard drops its Basic Auth credentials on
    any 401.
    """
    if _app_config is None:
        raise HTTPException(status_code=503, detail="Not initialised")
    if auth_configured():
        require_auth(credentials)
    elif _app_config.system.overloadAuth.enabled and not check_overload_token(
        current_token
    ):
        raise HTTPException(status_code=403, detail=CURRENT_TOKEN_DETAIL)
