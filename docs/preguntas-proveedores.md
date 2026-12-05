# Preguntas para los proveedores de máquinas

Lo que necesitamos de cada proveedor para probar contra un entorno real. Además de las respuestas, a los dos hay que pasarles la URL pública (HTTPS) donde vamos a recibir sus avisos.

## Batidos

1. ¿Cuál es la URL de la API para producción? ¿Hay un entorno de prueba o sandbox?
2. ¿Nos pasan las credenciales (`key` y `secret`)? ¿Son las mismas que usamos en `vps-powermix`?
3. ¿Qué datos de nuestra máquina necesitamos? (`deviceId`, `deviceNo`, `deviceTypeId` y el `goodsId` de cada batido)
4. ¿Podemos crear un código de canje por cada venta, en el momento, sin pasar por el panel? ¿Hay un límite por día?
5. ¿El código sirve una sola vez? ¿Vence? ¿Se puede usar apenas se crea?
6. En `produceCoffee`, ¿el campo `deviceNo` es obligatorio?
7. Cuando `produceCoffee` responde `true`, ¿significa que el pedido se recibió o que el batido ya se preparó?
8. Si mandamos `produceCoffee` dos veces con el mismo código, ¿prepara dos batidos o rechaza el segundo?
9. Sobre el aviso de resultado (`notifyUrl`):
   - ¿Qué datos manda?
   - ¿Avisa también cuando empieza a preparar, o solo al terminar?
   - ¿Reintenta si no respondemos? ¿Cuántas veces?
   - ¿Viene firmado de alguna forma?

## Snacks

1. ¿Usamos la API v6 o v7 para Argentina? ¿Cuál es la URL de prueba y cuál la de producción?
2. ¿Nos pasan `accessKey` y `appSecret`? ¿El `accessKey` va solo en el header o también en el body?
3. ¿Qué datos de nuestra máquina necesitamos? (`Mid` y los `productId` cargados en cada ranura)
4. ¿Nos pueden pasar un ejemplo real, en JSON, del pedido y de la respuesta de `/device/remote/shipment`? La tabla del PDF está desalineada.
5. Si repetimos el pedido con el mismo `PaymentOrderId`, ¿despacha de nuevo o lo reconoce como repetido?
6. Si un combo tiene dos snacks, ¿los mandamos en un solo pedido o en dos? Si van en dos, ¿se puede repetir el mismo `PaymentOrderId`?
7. ¿`retailPrice` cobra o descuenta algo, o es solo informativo? ¿Hace falta saldo o un contrato previo para despachar?
8. ¿Hay alguna consulta que nos diga si el producto efectivamente cayó, por número de pedido? Hoy la lista de pedidos solo muestra el estado del pedido, no el resultado del despacho.
9. Sobre el aviso de resultado:
   - ¿Dónde se configura su URL?
   - ¿Reintenta si no respondemos?
   - ¿Viene firmado o autenticado?
   - ¿Nos pueden pasar un ejemplo real?
