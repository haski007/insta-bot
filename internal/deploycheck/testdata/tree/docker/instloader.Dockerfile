FROM python:3.11-slim

WORKDIR /app

# ffmpeg merges separate video/audio streams from yt-dlp.
RUN apt-get update \
    && apt-get install -y --no-install-recommends ffmpeg \
    && rm -rf /var/lib/apt/lists/*

# yt-dlp needs a JS runtime to solve YouTube player challenges.
COPY --from=denoland/deno:bin /deno /usr/local/bin/deno

# curl-cffi lets yt-dlp impersonate a browser (the Facebook extractor asks for it).
# Facebook regularly breaks old yt-dlp releases: `make restart-instloader-fresh`
# rebuilds this layer without cache to pick up the latest yt-dlp.
# Install runtime dependencies (include SOCKS support for proxies)
RUN pip install --no-cache-dir \
    fastapi \
    "uvicorn[standard]" \
    instaloader \
    "requests[socks]" \
    "yt-dlp[default,curl-cffi]"

# Copy the instloader directory
COPY instloader/ /app/instloader/

EXPOSE 8003

CMD ["uvicorn", "instloader.server:app", "--host", "0.0.0.0", "--port", "8003"]
