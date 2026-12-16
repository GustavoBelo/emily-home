"""Remember a desktop voice grant in the logged-in user's Secret Service."""

from contextlib import contextmanager
from dataclasses import asdict, dataclass, replace
import fcntl
import hashlib
import json
import os
from pathlib import Path
import subprocess
import time
from urllib.parse import urlsplit


@dataclass
class Grant:
    access_token: str
    expires_at: float
    refresh_token: str | None = None
    client_id: str | None = None
    token_endpoint: str | None = None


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


async def refresh_endpoint(endpoint):
    import httpx2

    parts = urlsplit(endpoint)
    issuer = f"{parts.scheme}://{parts.netloc}"
    async with httpx2.AsyncClient(follow_redirects=False, timeout=10) as http:
        response = await http.get(issuer + "/.well-known/oauth-authorization-server")
    if response.status_code == 404:
        return None
    response.raise_for_status()
    metadata = response.json()
    if ("refresh_token" not in metadata.get("grant_types_supported", ())
            or "offline_access" not in metadata.get("scopes_supported", ())):
        return None
    url = metadata["token_endpoint"]
    target = urlsplit(url)
    if (metadata["issuer"].rstrip("/") != issuer or target.scheme != parts.scheme
            or target.netloc != parts.netloc or target.username or target.password
            or target.fragment):
        raise ValueError("Unexpected authorization server for Emily Voice")
    return url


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
                    refresh_token=token.refresh_token)
    keyring.save(grant)
    return grant.access_token
