FROM node:24-alpine AS build
ARG VITE_OPERATOR_PATH=/ops-7f3c
ARG VITE_OPERATOR_API_PATH=cp-7f3c
ARG VITE_API_PORT=48080
ARG VITE_STOREFRONT_URL=http://localhost:45173
ENV VITE_OPERATOR_PATH=$VITE_OPERATOR_PATH
ENV VITE_OPERATOR_API_PATH=$VITE_OPERATOR_API_PATH
ENV VITE_API_PORT=$VITE_API_PORT
ENV VITE_STOREFRONT_URL=$VITE_STOREFRONT_URL
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci
COPY . .
RUN npm run build

FROM nginx:1.27-alpine
COPY nginx.conf /etc/nginx/conf.d/default.conf
COPY --from=build /app/dist /usr/share/nginx/html
# 预压缩静态资源：配合 nginx 的 gzip_static，命中 .gz 时不再逐请求压缩。
RUN find /usr/share/nginx/html -type f \
      \( -name "*.js" -o -name "*.css" -o -name "*.svg" -o -name "*.json" -o -name "*.html" -o -name "*.txt" \) \
      -exec gzip -9 -k -f {} +
EXPOSE 80
