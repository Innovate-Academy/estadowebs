# EstadoWebs

Panel ligero para comprobar la disponibilidad de webs. Permite añadir y eliminar
sitios, ver su estado HTTP, tiempo de respuesta e historial reciente.

## Ejecutar

Necesitas Go 1.22 o posterior:

```sh
go run .
```

Abre [http://localhost:8080](http://localhost:8080). El servidor comprueba los
sitios cada 30 segundos y guarda la lista y el historial en `data/sites.json`.
La ubicación se puede cambiar con `SITES_DATA_PATH`.

Para compilar un ejecutable de Windows de 64 bits:

```sh
GOOS=windows GOARCH=amd64 go build -o estadowebs.exe .
```

Por defecto, el servidor solo escucha en `127.0.0.1:8080`. Para cambiar la
dirección de escucha, configura `ADDR`. En un servicio de alojamiento se puede
usar `PORT`; el servidor escuchará entonces en `0.0.0.0`.

## Publicar en Render

El archivo `render.yaml` configura el servicio Go, una comprobación de salud y
un disco persistente para `data/sites.json`. En Render, crea un Blueprint desde
este repositorio y la rama `main`. Al aplicar el Blueprint, configura
`ADMIN_PASSWORD` con una contraseña segura y privada. La web pedirá esa
contraseña al añadir o eliminar sitios; no la guardes en el código.

Este despliegue usa el plan de servicio más pequeño y un disco de 1 GB. Consulta
[los precios de Render](https://render.com/pricing) antes de confirmar el
despliegue. El plan gratuito no admite discos persistentes y se suspende por
inactividad, por lo que no es adecuado para conservar esta lista ni monitorizar
continuamente.
