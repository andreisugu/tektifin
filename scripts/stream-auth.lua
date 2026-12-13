-- Read-only HMAC-SHA256 signed media streaming for Tektifin (0 MB extra daemon)
-- URL format: /stream/<hmac-sha256-hex>/<exp-unix-hex>/<rel-path-under-Media>
local cached_secret = nil

local function get_secret()
  if cached_secret and #cached_secret >= 16 then
    return cached_secret
  end
  local f = io.open("/etc/lighttpd/stream.secret", "r")
  if not f then
    return nil
  end
  local s = (f:read("*a") or ""):gsub("%s+", "")
  f:close()
  if #s < 16 then
    return nil
  end
  cached_secret = s
  return cached_secret
end

local r = lighty.r
r.resp_header["Access-Control-Allow-Origin"] = "*"
r.resp_header["Access-Control-Allow-Methods"] = "GET, HEAD, OPTIONS"
r.resp_header["Access-Control-Allow-Headers"] = "Range, If-Range"
r.resp_header["Access-Control-Expose-Headers"] = "Content-Range, Content-Length, Accept-Ranges, ETag"
r.resp_header["Access-Control-Max-Age"] = "86400"

local method = r.req_attr["request.method"]
if method == "OPTIONS" then
  return 204
end
if method ~= "GET" and method ~= "HEAD" then
  return 405
end

local path = r.req_attr["uri.path"] or ""
local sig, exp_hex, rel = string.match(path, "^/stream/([0-9a-fA-F]+)/([0-9a-fA-F]+)/(.+)$")
if not sig or not exp_hex or not rel then
  return 403
end
if rel == ".." or string.match(rel, "^%.%./") or string.match(rel, "/%.%./") or string.match(rel, "/%.%.$") or string.find(rel, "\\", 1, true) or string.sub(rel, 1, 1) == "/" then
  return 403
end

local exp = tonumber(exp_hex, 16)
if not exp or exp < os.time() then
  return 403
end

local secret = get_secret()
if not secret then
  return 500
end

local expected = lighty.c.hmac("sha256", secret, exp_hex .. ":" .. rel)
if not expected or not lighty.c.digest_eq(string.lower(sig), string.lower(expected)) then
  return 403
end

r.req_attr["physical.path"] = "/mnt/media/" .. rel
return 0
