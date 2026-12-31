# ci-base plus Chromium, for the fractals staging flight check.
ARG CI_BASE_IMAGE
FROM ${CI_BASE_IMAGE}
ARG BASE_USER=ci
USER root
RUN apt-get update && apt-get install -y --no-install-recommends chromium fonts-dejavu-core && rm -rf /var/lib/apt/lists/* && chromium --version
USER ${BASE_USER}
