# EstadoWebs

Panel ligero para comprobar la disponibilidad de webs. Permite añadir y eliminar
sitios, ver su estado HTTP, tiempo de respuesta e historial reciente.

## Ejecutar localmente

Necesitas Go 1.22 o posterior:

```sh
go run .
```

Abre [http://localhost:8080](http://localhost:8080). En local, el servidor
comprueba los sitios cada 30 segundos y guarda la lista y el historial en
`data/sites.json`. La ubicación se puede cambiar con `SITES_DATA_PATH`.

Para compilar un ejecutable de Windows de 64 bits:

```sh
GOOS=windows GOARCH=amd64 go build -o estadowebs.exe .
```

## Publicar en Vercel Hobby

El proyecto se despliega desde la raíz con el framework Go; no necesita un
`Publish Directory`. `vercel.json` programa una comprobación diaria, que es la
frecuencia máxima permitida por Vercel Hobby.

Antes de desplegar:

1. Crea una base de datos PostgreSQL en Neon y copia su cadena de conexión
   (`DATABASE_URL`). El plan gratuito de Neon tiene límites propios.
2. Importa `Innovate-Academy/estadowebs` en Vercel con el directorio raíz vacío.
   Vercel detectará Go a partir de `go.mod` y `main.go`.
3. Configura estas variables de entorno en el proyecto:
   - `DATABASE_URL`: cadena de conexión de Neon.
   - `REQUIRE_DATABASE`: `true`.
   - `REQUIRE_ADMIN_PASSWORD`: `true`.
   - `ADMIN_PASSWORD`: contraseña privada para añadir y borrar webs.
   - `CRON_SECRET`: secreto aleatorio para autorizar el cron diario.
4. Despliega el proyecto. No incluyas secretos en el repositorio.

El almacenamiento local de Vercel es efímero; las webs y su historial se guardan
en PostgreSQL. Vercel Hobby ejecuta el cron una vez al día. Para comprobar cada
30 segundos, ejecuta la aplicación localmente o usa un servidor permanente.
