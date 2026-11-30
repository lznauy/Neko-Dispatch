# 构建阶段：编译 nekodispatch
FROM golang:1.26 AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -o /out/nekodispatch .

# 运行阶段保留 Go 工具链，首次启动时编译挂载的 NekoCode 源码
FROM golang:1.26
COPY --from=build /out/nekodispatch /usr/local/bin/nekodispatch
COPY entrypoint.sh /entrypoint.sh
RUN ln -s nekodispatch /usr/local/bin/wecom-bot \
    && chmod +x /entrypoint.sh \
    && mkdir -p /app/workspace /opt/NekoCode
WORKDIR /app
ENTRYPOINT ["/entrypoint.sh"]
