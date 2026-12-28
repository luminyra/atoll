# Build the workload and probe targets separately. Keep the envd entrypoint
# from Tencent's published base. Bind the resulting images by repository digest.
FROM ghcr.io/tencentcloud/cubesandbox-base@sha256:a1dd972a4eef85448f967daed3bda42c6be2b7f42bf64c1f4d38e63b3e935472 AS workload
RUN install -d -m 0700 -o 65534 -g 65534 /work

FROM workload AS probe
RUN apt-get update && apt-get install -y --no-install-recommends python3 && rm -r /var/lib/apt/lists/*
