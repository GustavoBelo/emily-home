"""Remember a desktop voice grant in the logged-in user's Secret Service."""

from contextlib import contextmanager
from dataclasses import asdict, dataclass, replace
from base64 import urlsafe_b64encode
import fcntl
import hashlib
import json
import os
from pathlib import Path
import subprocess
import secrets
import time
from urllib.parse import urlencode, urlsplit


@dataclass
class Grant:
    access_token: str
    expires_at: float
    refresh_token: str | None = None
    client_id: str | None = None
    token_endpoint: str | None = None
    scope: str = ""


class Keyring:
    def __init__(self, endpoint):
        self.endpoint = endpoint
        self.attributes = ["application", "emily-home", "endpoint", endpoint]

    @contextmanager
    def lock(self):
        identity = hashlib.sha256(self.endpoint.encode()).hexdigest()
        path = Path(os.environ["XDG_RUNTIME_DIR"]) / f"emily-oauth-{identity}.lock"
        with open(path, "a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            yield

    def load(self):
        result = subprocess.run(["secret-tool", "lookup", *self.attributes],
                                capture_output=True, text=True, timeout=15)
        if result.returncode == 1 and not result.stderr:
            return None
        result.check_returncode()
        return Grant(**json.loads(result.stdout))

    def save(self, grant):
        subprocess.run(["secret-tool", "store", "--label=Emily Home", *self.attributes],
                       input=json.dumps(asdict(grant)), capture_output=True, text=True,
                       timeout=15, check=True)


def issuer_endpoint(issuer, url):
    target = urlsplit(url)
    if (f"{target.scheme}://{target.netloc}" != issuer
            or target.username or target.password or target.query or target.fragment):
        raise ValueError("Unexpected authorization server for Emily Voice")
    return url


async def issuer_metadata(endpoint):
    import httpx2

    parts = urlsplit(endpoint)
    issuer = f"{parts.scheme}://{parts.netloc}"
    async with httpx2.AsyncClient(follow_redirects=False, timeout=10) as http:
        response = await http.get(issuer + "/.well-known/oauth-authorization-server")
    if response.status_code == 404:
        return issuer, {}
    response.raise_for_status()
    metadata = response.json()
    if metadata["issuer"].rstrip("/") != issuer:
        raise ValueError("Unexpected OAuth issuer for Emily Voice")
    return issuer, metadata


async def refresh_endpoint(endpoint, required_scope=None):
    issuer, metadata = await issuer_metadata(endpoint)
    scopes = metadata.get("scopes_supported", ())
    if required_scope and required_scope not in scopes:
        return None
    if ("refresh_token" not in metadata.get("grant_types_supported", ())
            or "offline_access" not in scopes):
        return None
    return issuer_endpoint(issuer, metadata["token_endpoint"])


async def authorize_agenda(endpoint, callback, redirect, receive):
    import httpx2
    from mcp.shared.auth import OAuthClientInformationFull, OAuthToken

    issuer, metadata = await issuer_metadata(endpoint)
    register = issuer_endpoint(issuer, metadata["registration_endpoint"])
    authorize = issuer_endpoint(issuer, metadata["authorization_endpoint"])
    exchange = issuer_endpoint(issuer, metadata["token_endpoint"])
    scope = "diagnostics voice offline_access agenda.read"
    verifier = secrets.token_urlsafe(48)
    state = secrets.token_urlsafe(32)
    challenge = urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b"=").decode()
    async with httpx2.AsyncClient(follow_redirects=False, timeout=15) as http:
        response = await http.post(register, json={
            "client_name": "Emily Voice", "redirect_uris": [callback],
            "grant_types": ["authorization_code", "refresh_token"], "response_types": ["code"],
            "token_endpoint_auth_method": "none", "scope": scope,
        })
        response.raise_for_status()
        client = OAuthClientInformationFull.model_validate_json(response.content)
        await redirect(authorize + "?" + urlencode({
            "response_type": "code", "client_id": client.client_id, "redirect_uri": callback,
            "scope": scope, "state": state, "code_challenge": challenge,
            "code_challenge_method": "S256", "resource": endpoint,
        }))
        result = await receive()
        if result.state != state or (result.iss and result.iss.rstrip("/") != issuer):
            raise ValueError("OAuth callback did not match the Emily authorization")
        response = await http.post(exchange, data={
            "grant_type": "authorization_code", "client_id": client.client_id,
            "code": result.code, "redirect_uri": callback, "code_verifier": verifier,
            "resource": endpoint,
        })
        response.raise_for_status()
        return OAuthToken.model_validate_json(response.content), client


async def refresh(keyring, old):
    import httpx2
    from mcp.shared.auth import OAuthToken

    if not all((old.refresh_token, old.client_id, old.token_endpoint)):
        return None
    # A lost response leaves the old refresh token's state ambiguous. Discard
    # it before sending so the next launch cannot accidentally replay it.
    keyring.save(replace(old, refresh_token=None))
    async with httpx2.AsyncClient(follow_redirects=False, timeout=15) as http:
        response = await http.post(old.token_endpoint, data={
            "grant_type": "refresh_token", "client_id": old.client_id,
            "refresh_token": old.refresh_token,
        })
    if response.status_code in (400, 401):
        if response.json().get("error") in ("invalid_grant", "invalid_client"):
            return None
    response.raise_for_status()
    token = OAuthToken.model_validate_json(response.content)
    grant = replace(old, access_token=token.access_token,
                    expires_at=time.time() + (token.expires_in or 0),
                    scope=token.scope or old.scope,
                    refresh_token=token.refresh_token)
    keyring.save(grant)
    return grant.access_token
